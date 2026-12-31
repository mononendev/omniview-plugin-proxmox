import { Button, DataTable, Notice, SearchField, SectionCard, SegmentedControl, Stack, StatStrip, TextInput, type DataTableColumn } from '@omniviewdev/kit';
import { callAction, jsonToValue, valueToJSON } from '@omniviewdev/runtime/ui/v2';
import { useCallback, useEffect, useRef, useState } from 'react';

import { retryWords, TryAgain } from '../broker/retry';
import { useBrokerChanged } from '../broker/events';
import { pauseAfter, readFailureOf, type ReadFailure } from '../broker/readFailure';
import { Canceled, KeptLine, ReadFailureNotice, Starting } from '../broker/start';
import { PLUGIN_ID, RESOURCE_KEYS } from '../constants';
import type { Entry } from '../data/entries';
import { formatBytes } from '../utils/format';

import { brokerOfAnswer, drivesOf, headerOf, interfacesOf, processesOf, servicesOf, socketsOf, threadsOf, unavailableOf, type DriveRow, type InterfaceRow, type ProcessRow, type ServiceRow, type SocketRow, type ThreadRow } from './model';

/** The types with a Host tab: a node's views and a guest's Host view. */
export const HOST_TYPES: ReadonlySet<string> = new Set([RESOURCE_KEYS.node, RESOURCE_KEYS.virtualMachine, RESOURCE_KEYS.container]);

/** Why a view is empty when the broker is off or not bundled. */
export const NO_VIEW: Readonly<Record<string, string>> = {
  off: 'The cluster does not let the plugin run the broker on its nodes. Set broker: {enabled: true} in its ssh section in clusters.yaml to see what the node runs.',
  not_bundled: 'This build of the plugin does not contain the broker.',
};

const NODE_VIEWS = [
  { value: 'host-processes', label: 'Processes' },
  { value: 'host-services', label: 'Services' },
  { value: 'host-sockets', label: 'Sockets' },
  { value: 'host-drives', label: 'Disks and drives' },
] as const;

/** How often a view asks again while the broker starts. */
export const START_POLL_MS = 2_000;

/** A view's filters as typed: a name, a PID, a guest (qemu/300, lxc/201 or a VMID) and a state. */
export type Filters = { readonly name: string; readonly pid: string; readonly guest: string; readonly state: string };
const NO_FILTERS: Filters = { name: '', pid: '', guest: '', state: '' };

/** The filters each view takes, as the backend declares them. */
const VIEW_FILTERS: Readonly<Record<string, ReadonlyArray<keyof Filters>>> = {
  'host-processes': ['name', 'pid', 'guest', 'state'],
  'host-services': ['name', 'pid', 'state'],
  'host-sockets': ['name', 'pid', 'guest', 'state'],
  'host-drives': ['name', 'guest'],
  'host-view': ['name', 'pid', 'state'],
};

const STATE_HINT: Readonly<Record<string, string>> = { 'host-processes': 'R, S, D', 'host-services': 'failed', 'host-sockets': 'LISTEN', 'host-view': 'R, S, D' };

/** What a view's rows are, and the order its cut keeps. */
const ROWS: Readonly<Record<string, { readonly noun: string; readonly order: string }>> = {
  'host-processes': { noun: 'processes', order: 'those using the most CPU first, then the most memory' },
  'host-services': { noun: 'services', order: 'failed ones first, then running ones' },
  'host-sockets': { noun: 'sockets', order: 'listening ones first' },
  'host-drives': { noun: 'block devices', order: 'by name' },
  'host-view': { noun: 'processes', order: 'those using the most CPU first, then the most memory' },
};

/** The action input of the filters a view takes; empty ones are left out. */
export function filterInput(action: string, filters: Filters): Record<string, string | number> {
  const input: Record<string, string | number> = {};
  for (const key of VIEW_FILTERS[action] ?? []) {
    const value = filters[key].trim();
    if (value !== '') input[key] = key === 'pid' ? Number(value) : value;
  }
  return input;
}

type Read = { readonly answer?: unknown; readonly error?: ReadFailure | undefined; readonly busy: boolean; readonly silentSeconds?: number | undefined };
type Done = { readonly key: string; readonly round: number; readonly answer?: unknown; readonly error?: ReadFailure | undefined; readonly silentSince?: number | undefined; readonly silentSeconds?: number | undefined };

/**
 * Reads one view once when it opens and again on Refresh; nothing is watched. An answer belongs to the view and filters it was read for: another view or other filters show "Reading…", never the
 * previous view's rows. A Refresh keeps the rows until the new answer replaces them.
 */
function useHostRead(entry: Entry, action: string, input: Record<string, string | number>): Read & { readonly refresh: () => void } {
  const [round, setRound] = useState(0);
  // While the broker starts, which takes minutes over a slow link, the view asks again every 2 s: the answer carries the progress, and asking keeps the plugin's hold on the start.
  const [tick, setTick] = useState(0);
  const [done, setDone] = useState<Done | undefined>(undefined);
  const route = entry.record.route;
  const reference = entry.record.record.reference;
  const key = JSON.stringify([action, input]);
  const last = useRef<Done | undefined>(undefined);
  const failures = useRef(0);
  useEffect(() => {
    const abort = new AbortController();
    let timer: number | undefined;
    let waitShown: (() => void) | undefined;
    const later = (ms: number) => {
      timer = window.setTimeout(() => {
        // A page that is hidden asks again when it is shown.
        if (document.visibilityState === 'visible') return setTick((n) => n + 1);
        waitShown = () => {
          if (document.visibilityState !== 'visible') return;
          document.removeEventListener('visibilitychange', waitShown!);
          setTick((n) => n + 1);
        };
        document.addEventListener('visibilitychange', waitShown);
      }, ms);
    };
    const finish = (next: Done) => {
      last.current = next;
      setDone(next);
    };
    callAction({ pluginID: PLUGIN_ID, request: { route, action, input: jsonToValue(input), reference }, signal: abort.signal })
      .then((value) => {
        if (abort.signal.aborted) return;
        const answer = valueToJSON(value);
        failures.current = 0;
        finish({ key, round, answer });
        const broker = unavailableOf(answer)?.broker;
        if (broker?.state === 'starting') later(START_POLL_MS);
        // The backend promised to try again by itself at this time; a page that is open asks then, so that the promise is true.
        else if (broker !== undefined && broker.retryAt !== undefined && !broker.needsRetry) later(Math.max(START_POLL_MS, Date.parse(broker.retryAt) - Date.now() + 1000));
      })
      .catch((failure: unknown) => {
        if (abort.signal.aborted) return;
        const failed = readFailureOf(failure);
        failures.current += 1;
        const before = last.current;
        // A question that failed or came late while the broker starts is no result: the last known state stays, and the page asks again.
        if (before?.key === key && unavailableOf(before.answer)?.broker.state === 'starting') {
          const since = before.silentSince ?? Date.now();
          finish({ ...before, round, error: failed, silentSince: since, silentSeconds: Math.max(1, Math.round((Date.now() - since) / 1000)) });
          later(START_POLL_MS);
          return;
        }
        finish({ key, round, error: failed });
        // A refusal is not asked again. A cause that passes is, with growing pauses, and the page says so.
        if (failed.passing) later(pauseAfter(failures.current));
      });
    return () => {
      abort.abort();
      window.clearTimeout(timer);
      if (waitShown !== undefined) document.removeEventListener('visibilitychange', waitShown);
    };
    // The view reads the object the page names, again on Refresh, another view or other filters, while the broker starts and when its retry time comes.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key, round, tick]);
  const refresh = useCallback(() => setRound((n) => n + 1), []);
  useBrokerChanged(route.connection, String(entry.data.node ?? ''), refresh);
  if (done?.key !== key) return { busy: true, refresh };
  return { answer: done.answer, error: done.error, busy: done.round !== round, silentSeconds: done.silentSeconds, refresh };
}

const text = (value: string | number | undefined): string => (value === undefined || value === '' ? '—' : String(value));
const size = (value: number | undefined): string => (value === undefined ? '—' : formatBytes(value));
const seconds = (value: number | undefined): string => (value === undefined ? '—' : `${value.toFixed(1)} s`);
const count = (n: number): string => n.toLocaleString('en-US');

function processColumns(commandLines: boolean): ReadonlyArray<DataTableColumn<ProcessRow>> {
  const columns: Array<DataTableColumn<ProcessRow>> = [
    { id: 'pid', header: 'PID', fit: 'fixed', width: 90, align: 'end', cell: (p) => p.pid, sortKey: (p) => p.pid, sortKind: 'number' },
    { id: 'name', header: 'Name', fit: 'id', cell: (p) => p.name, text: (p) => p.name, sortKey: (p) => p.name },
    { id: 'guest', header: 'Guest', fit: 'fixed', width: 110, cell: (p) => text(p.guest?.id), text: (p) => p.guest?.id ?? '', sortKey: (p) => p.guest?.id ?? '' },
    { id: 'user', header: 'User', fit: 'fixed', width: 90, cell: (p) => p.user, sortKey: (p) => p.user },
    { id: 'state', header: 'State', fit: 'fixed', width: 70, cell: (p) => text(p.state), sortKey: (p) => p.state },
    { id: 'cores', header: 'CPU cores', fit: 'fixed', width: 100, align: 'end', cell: (p) => (p.cpuCores === undefined ? '—' : p.cpuCores.toFixed(2)), sortKey: (p) => p.cpuCores, sortKind: 'number' },
    { id: 'rss', header: 'Memory', fit: 'fixed', width: 100, align: 'end', cell: (p) => size(p.rssBytes), sortKey: (p) => p.rssBytes, sortKind: 'number' },
    { id: 'cpu', header: 'CPU time', fit: 'fixed', width: 100, align: 'end', cell: (p) => seconds(p.cpuSeconds), sortKey: (p) => p.cpuSeconds, sortKind: 'number' },
    { id: 'threads', header: 'Threads', fit: 'fixed', width: 80, align: 'end', cell: (p) => text(p.threads), sortKey: (p) => p.threads, sortKind: 'number' },
    { id: 'group', header: 'Control group', fit: 'flex', cell: (p) => text(p.group), text: (p) => p.group ?? '' },
  ];
  if (commandLines) columns.push({ id: 'command', header: 'Command line', fit: 'flex', cell: (p) => text(p.commandLine), text: (p) => p.commandLine ?? '' });
  return columns;
}

const SERVICE_COLUMNS: ReadonlyArray<DataTableColumn<ServiceRow>> = [
  { id: 'name', header: 'Service', fit: 'id', cell: (s) => s.name, text: (s) => s.name, sortKey: (s) => s.name },
  { id: 'active', header: 'State', fit: 'fixed', width: 150, cell: (s) => `${s.active} (${s.sub})`, sortKey: (s) => s.active },
  { id: 'pid', header: 'Main PID', fit: 'fixed', width: 90, align: 'end', cell: (s) => text(s.mainPid) },
  { id: 'exit', header: 'Last exit', fit: 'fixed', width: 90, align: 'end', cell: (s) => text(s.lastExitStatus) },
  { id: 'description', header: 'Description', fit: 'flex', cell: (s) => s.description, text: (s) => s.description },
];

function ownersText(s: SocketRow): string {
  if (s.owners.length === 0) return '—';
  const owners = s.owners.map((o) => `${o.name ?? '?'} (${o.pid})${o.guest === undefined ? '' : ` ${o.guest}`}`).join(', ');
  return s.moreOwners > 0 ? `${owners} and ${count(s.moreOwners)} more` : owners;
}

const SOCKET_COLUMNS: ReadonlyArray<DataTableColumn<SocketRow>> = [
  { id: 'protocol', header: 'Protocol', fit: 'fixed', width: 80, cell: (s) => s.protocol, sortKey: (s) => s.protocol },
  { id: 'local', header: 'Local', fit: 'id', cell: (s) => s.local, text: (s) => s.local, sortKey: (s) => s.local },
  { id: 'remote', header: 'Remote', fit: 'flex', cell: (s) => s.remote, text: (s) => s.remote },
  { id: 'state', header: 'State', fit: 'fixed', width: 110, cell: (s) => s.state, sortKey: (s) => s.state },
  { id: 'owners', header: 'Owners', fit: 'flex', cell: ownersText, text: (s) => s.owners.map((o) => o.name ?? '').join(' ') },
];

const DRIVE_COLUMNS: ReadonlyArray<DataTableColumn<DriveRow>> = [
  { id: 'name', header: 'Device', fit: 'id', cell: (d) => d.name, text: (d) => d.name, sortKey: (d) => d.name },
  { id: 'size', header: 'Size', fit: 'fixed', width: 100, align: 'end', cell: (d) => size(d.sizeBytes), sortKey: (d) => d.sizeBytes, sortKind: 'number' },
  { id: 'drive', header: 'Drive', fit: 'flex', cell: (d) => text(d.drive), text: (d) => d.drive ?? '' },
  { id: 'shelf', header: 'Shelf', fit: 'flex', cell: (d) => text(d.shelf), text: (d) => d.shelf ?? '' },
  { id: 'slot', header: 'Slot', fit: 'fixed', width: 100, cell: (d) => `${text(d.slot)}${d.fault ? ' (fault)' : ''}` },
  { id: 'volume', header: 'Volume', fit: 'flex', cell: (d) => text(d.volume), text: (d) => d.volume ?? '' },
  { id: 'vmid', header: 'Guest', fit: 'fixed', width: 80, align: 'end', cell: (d) => text(d.vmid), sortKey: (d) => d.vmid, sortKind: 'number' },
  { id: 'path', header: 'Path', fit: 'flex', cell: (d) => text(d.path), text: (d) => d.path ?? '' },
];

const INTERFACE_COLUMNS: ReadonlyArray<DataTableColumn<InterfaceRow>> = [
  { id: 'name', header: 'Interface', fit: 'id', cell: (i) => i.name, text: (i) => i.name },
  { id: 'device', header: 'Device', fit: 'fixed', width: 80, cell: (i) => text(i.device) },
  { id: 'bridge', header: 'Bridge', fit: 'fixed', width: 100, cell: (i) => text(i.bridge) },
  { id: 'up', header: 'Link', fit: 'fixed', width: 70, cell: (i) => (i.up ? 'up' : 'down') },
  { id: 'mac', header: 'MAC', fit: 'fixed', width: 160, cell: (i) => text(i.mac) },
  { id: 'rx', header: 'Received', fit: 'fixed', width: 100, align: 'end', cell: (i) => size(i.rxBytes) },
  { id: 'tx', header: 'Sent', fit: 'fixed', width: 100, align: 'end', cell: (i) => size(i.txBytes) },
];

const THREAD_COLUMNS: ReadonlyArray<DataTableColumn<ThreadRow>> = [
  { id: 'tid', header: 'TID', fit: 'fixed', width: 90, align: 'end', cell: (t) => t.tid, sortKey: (t) => t.tid, sortKind: 'number' },
  { id: 'name', header: 'Name', fit: 'id', cell: (t) => t.name, text: (t) => t.name, sortKey: (t) => t.name },
  { id: 'kind', header: 'Kind', fit: 'fixed', width: 80, cell: (t) => (t.vcpu === undefined ? t.kind : `vCPU ${t.vcpu}`), sortKey: (t) => t.kind },
  { id: 'cpu', header: 'CPU time', fit: 'fixed', width: 100, align: 'end', cell: (t) => seconds(t.cpuSeconds), sortKey: (t) => t.cpuSeconds, sortKind: 'number' },
  { id: 'state', header: 'State', fit: 'fixed', width: 100, cell: (t) => text(t.state) },
];

const COMMAND_LINES_OFF = 'Command lines are hidden: they can hold secrets. Set broker: {command_lines: true} in the cluster’s ssh section to show them to people; agents never get them.';

/** What the two CPU columns are. The broker measures between two of its samples at least a quarter of a second apart; the record does not say how far. */
const CPU_WORDS =
  'CPU cores is what a process used recently, between two of the broker’s reads at least a quarter of a second apart: 1.00 is one CPU fully busy; a process that started since the earlier read has none. CPU time is all it used since it started.';

/** What a read shows before its rows: progress, a failure, the broker's state. */
function Preamble({ read, entry, again }: { readonly read: Read; readonly entry: Entry; readonly again: () => void }): React.ReactNode | undefined {
  if (read.answer === undefined) {
    return read.error === undefined ? <Notice tone="info" live="status">Reading from the node’s systems broker…</Notice> : <ReadFailureNotice failure={read.error} onTryAgain={again} />;
  }
  const unavailable = unavailableOf(read.answer);
  if (unavailable?.broker.state === 'starting') return <Starting entry={entry} broker={unavailable.broker} onCanceled={again} silentSeconds={read.error === undefined ? undefined : read.silentSeconds} />;
  if (unavailable?.broker.canceled === true) return <Canceled entry={entry} broker={unavailable.broker} onRetried={again} />;
  if (unavailable !== undefined) {
    return (
      <Stack gap={8}>
        <Notice tone={unavailable.state === 'off' ? 'info' : 'warning'} title={unavailable.title}>
          {NO_VIEW[unavailable.state] ?? [unavailable.message, retryWords(unavailable.retryAt, unavailable.needsRetry)].filter(Boolean).join(' ')}
        </Notice>
        {unavailable.state === 'failed' ? <TryAgain entry={entry} onRetried={again} /> : null}
        <KeptLine broker={unavailable.broker} />
      </Stack>
    );
  }
  return undefined;
}

/** The read's limits, and how many of the matching rows the view shows. */
function Limits({ answer, action }: { readonly answer: unknown; readonly action: string }) {
  const header = headerOf(answer);
  const rows = ROWS[action];
  const cut = header.shown !== undefined && header.matched !== undefined && header.shown < header.matched && rows !== undefined;
  return (
    <>
      {cut ? (
        <Notice tone="info" title="Too many to show">
          {`Showing ${count(header.shown ?? 0)} of ${count(header.matched ?? 0)} ${rows.noun}, ${rows.order}. Use a filter to see the others.`}
        </Notice>
      ) : null}
      {header.limitations.length === 0 && !header.partial ? null : (
        <Notice tone="warning" title={header.partial ? 'Partial read' : 'Read limits'}>
          {header.limitations.join(' ')}
        </Notice>
      )}
    </>
  );
}

/** The filters of a view: typed as a draft, read on Enter or Apply. */
function FilterBar({ action, applied, onApply, answer }: { readonly action: string; readonly applied: Filters; readonly onApply: (filters: Filters) => void; readonly answer: unknown }) {
  const [draft, setDraft] = useState<Filters>(applied);
  const keys = VIEW_FILTERS[action] ?? [];
  const header = headerOf(answer);
  const apply = () => onApply(draft);
  const set = (key: keyof Filters) => (value: string) => setDraft((d) => ({ ...d, [key]: value }));
  const active = Object.values(applied).some((v) => v.trim() !== '');
  return (
    <Stack direction="row" gap={8} align="center">
      {keys.includes('name') ? (
        <SearchField
          size="row"
          label="Filter by name"
          placeholder="Name"
          value={draft.name}
          onValueChange={set('name')}
          onSubmit={apply}
          count={header.shown === undefined || header.matched === undefined ? '' : `${count(header.shown)} of ${count(header.matched)}`}
        />
      ) : null}
      {keys.includes('pid') ? <TextInput label="PID" placeholder="PID" width="short" mono value={draft.pid} maxLength={10} allows={(t) => /^[0-9]*$/.test(t)} onValueChange={set('pid')} onCommit={apply} /> : null}
      {keys.includes('guest') ? <TextInput label="Guest" placeholder="qemu/300" width="short" mono value={draft.guest} maxLength={20} onValueChange={set('guest')} onCommit={apply} /> : null}
      {keys.includes('state') ? <TextInput label="State" placeholder={STATE_HINT[action] ?? 'State'} width="short" value={draft.state} maxLength={32} onValueChange={set('state')} onCommit={apply} /> : null}
      <Button size="row" onClick={apply}>
        Apply
      </Button>
      {active ? (
        <Button
          size="row"
          variant="ghost"
          onClick={() => {
            setDraft(NO_FILTERS);
            onApply(NO_FILTERS);
          }}
        >
          Clear
        </Button>
      ) : null}
    </Stack>
  );
}

function NodeView({ action, answer }: { readonly action: string; readonly answer: unknown }) {
  const a = answer as Readonly<Record<string, unknown>>;
  switch (action) {
    case 'host-processes': {
      const rows = processesOf(a.processes);
      const commandLines = a.commandLines === true;
      return (
        <Stack gap={12}>
          <Notice tone="info">{[CPU_WORDS, commandLines ? '' : COMMAND_LINES_OFF].filter(Boolean).join(' ')}</Notice>
          <DataTable label="Processes" rows={rows} getRowKey={(p) => p.id} columns={processColumns(commandLines)} maxHeight={560} />
        </Stack>
      );
    }
    case 'host-services':
      return <DataTable label="Services" rows={servicesOf(a.services)} getRowKey={(s) => s.name} columns={SERVICE_COLUMNS} maxHeight={560} />;
    case 'host-sockets':
      return <DataTable label="Sockets" rows={socketsOf(a.sockets)} getRowKey={(s) => s.id} columns={SOCKET_COLUMNS} maxHeight={560} />;
    default:
      return <DataTable label="Disks and drives" rows={drivesOf(a.disks)} getRowKey={(d) => d.name} columns={DRIVE_COLUMNS} maxHeight={560} />;
  }
}

function GuestView({ answer }: { readonly answer: unknown }) {
  const a = answer as Readonly<Record<string, unknown>>;
  const processes = processesOf(a.processes);
  const commandLines = a.commandLines === true;
  const threads = a.threads === undefined ? undefined : threadsOf(a.threads);
  return (
    <Stack gap={12}>
      <SectionCard title="Processes" meta={`on node ${typeof a.node === 'string' ? a.node : ''}, from the guest’s control group`}>
        <Notice tone="info">{[CPU_WORDS, commandLines ? '' : COMMAND_LINES_OFF].filter(Boolean).join(' ')}</Notice>
        <DataTable label="Processes" rows={processes} getRowKey={(p) => p.id} columns={processColumns(commandLines)} maxHeight={320} />
      </SectionCard>
      {threads === undefined ? null : (
        <SectionCard title="QEMU threads" meta="by name">
          {threads.note === undefined ? (
            <Stack gap={8}>
              <StatStrip label="Threads by kind" items={Object.entries(threads.byKind).map(([kind, n]) => ({ id: kind, label: kind, value: String(n) }))} />
              <DataTable label="QEMU threads" rows={threads.rows} getRowKey={(t) => String(t.tid)} columns={THREAD_COLUMNS} maxHeight={320} />
            </Stack>
          ) : (
            <Notice tone="info">{threads.note}</Notice>
          )}
        </SectionCard>
      )}
      <SectionCard title="Network interfaces" meta="tap and veth, by name">
        <DataTable label="Network interfaces" rows={interfacesOf(a.interfaces)} getRowKey={(i) => i.name} columns={INTERFACE_COLUMNS} maxHeight={240} />
      </SectionCard>
      <SectionCard title="Volumes" meta="LVM and ZFS, by name">
        <DataTable label="Volumes" rows={drivesOf(a.volumes)} getRowKey={(d) => d.name} columns={DRIVE_COLUMNS} maxHeight={240} />
      </SectionCard>
    </Stack>
  );
}

/**
 * The Host tab: for a node, its processes, services, sockets and drives; for a guest, what its node runs for it. Each view is read once from the node's systems broker when it opens and again on
 * Refresh or Apply. It shows at most 2,000 rows, those that matter first; its filters are applied before that cut. The broker starts only for these reads, never for an agent.
 */
export function HostTab({ entry }: { readonly entry: Entry }) {
  const node = entry.type === RESOURCE_KEYS.node;
  const [view, setView] = useState<string>(NODE_VIEWS[0].value);
  const [filters, setFilters] = useState<Filters>(NO_FILTERS);
  const action = node ? view : 'host-view';
  const read = useHostRead(entry, action, filterInput(action, filters));
  const preamble = Preamble({ read, entry, again: read.refresh });
  return (
    <Stack gap={12}>
      <Stack direction="row" gap={8} align="center">
        {node ? (
          <SegmentedControl
            label="View"
            options={NODE_VIEWS.map(({ value, label }) => ({ value, label }))}
            value={view}
            onValueChange={(next) => {
              setView(next);
              setFilters(NO_FILTERS);
            }}
          />
        ) : null}
        <Button size="row" variant="ghost" icon="refresh" {...(read.busy ? { disabledReason: 'Reading…' } : {})} onClick={read.refresh}>
          Refresh
        </Button>
      </Stack>
      <FilterBar key={action} action={action} applied={filters} onApply={setFilters} answer={read.answer} />
      {preamble ?? (
        <>
          {read.error === undefined ? null : <ReadFailureNotice failure={read.error} onTryAgain={read.refresh} />}
          <KeptLine broker={brokerOfAnswer(read.answer)} />
          <Limits answer={read.answer} action={action} />
          {node ? <NodeView action={action} answer={read.answer} /> : <GuestView answer={read.answer} />}
        </>
      )}
    </Stack>
  );
}

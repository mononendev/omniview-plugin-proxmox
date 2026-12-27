import { Button, DataTable, Notice, SectionCard, SegmentedControl, Stack, StatStrip, type DataTableColumn } from '@omniviewdev/kit';
import { callAction, jsonToValue, parseAppError, valueToJSON } from '@omniviewdev/runtime/ui/v2';
import { useCallback, useEffect, useState } from 'react';

import { retryWords, TryAgain } from '../broker/retry';
import { PLUGIN_ID, RESOURCE_KEYS } from '../constants';
import type { Entry } from '../data/entries';
import { formatBytes } from '../utils/format';

import { drivesOf, headerOf, interfacesOf, processesOf, servicesOf, socketsOf, threadsOf, unavailableOf, type DriveRow, type InterfaceRow, type ProcessRow, type ServiceRow, type SocketRow, type ThreadRow } from './model';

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

type Read = { readonly answer?: unknown; readonly error?: string | undefined; readonly busy: boolean };

/** Reads one view once when it opens and again on Refresh; nothing is watched. */
function useHostRead(entry: Entry, action: string): Read & { readonly refresh: () => void } {
  const [read, setRead] = useState<Read>({ busy: true });
  const [round, setRound] = useState(0);
  const route = entry.record.route;
  const reference = entry.record.record.reference;
  useEffect(() => {
    const abort = new AbortController();
    callAction({ pluginID: PLUGIN_ID, request: { route, action, input: jsonToValue({}), reference }, signal: abort.signal })
      .then((value) => !abort.signal.aborted && setRead({ answer: valueToJSON(value), busy: false }))
      .catch((failure: unknown) => !abort.signal.aborted && setRead({ error: parseAppError(failure).detail, busy: false }));
    return () => abort.abort();
    // The view reads the object the page names, again only on Refresh or another view.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [action, round]);
  const refresh = useCallback(() => {
    setRead((previous) => ({ ...previous, busy: true }));
    setRound((n) => n + 1);
  }, []);
  return { ...read, refresh };
}

const text = (value: string | number | undefined): string => (value === undefined || value === '' ? '—' : String(value));
const size = (value: number | undefined): string => (value === undefined ? '—' : formatBytes(value));
const seconds = (value: number | undefined): string => (value === undefined ? '—' : `${value.toFixed(1)} s`);

function processColumns(commandLines: boolean): ReadonlyArray<DataTableColumn<ProcessRow>> {
  const columns: Array<DataTableColumn<ProcessRow>> = [
    { id: 'pid', header: 'PID', fit: 'fixed', width: 90, align: 'end', cell: (p) => p.pid, sortKey: (p) => p.pid, sortKind: 'number' },
    { id: 'name', header: 'Name', fit: 'id', cell: (p) => p.name, text: (p) => p.name, sortKey: (p) => p.name },
    { id: 'guest', header: 'Guest', fit: 'fixed', width: 110, cell: (p) => text(p.guest?.id), text: (p) => p.guest?.id ?? '', sortKey: (p) => p.guest?.id ?? '' },
    { id: 'user', header: 'User', fit: 'fixed', width: 90, cell: (p) => p.user, sortKey: (p) => p.user },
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

const SOCKET_COLUMNS: ReadonlyArray<DataTableColumn<SocketRow>> = [
  { id: 'protocol', header: 'Protocol', fit: 'fixed', width: 80, cell: (s) => s.protocol, sortKey: (s) => s.protocol },
  { id: 'local', header: 'Local', fit: 'id', cell: (s) => s.local, text: (s) => s.local, sortKey: (s) => s.local },
  { id: 'remote', header: 'Remote', fit: 'flex', cell: (s) => s.remote, text: (s) => s.remote },
  { id: 'state', header: 'State', fit: 'fixed', width: 110, cell: (s) => s.state, sortKey: (s) => s.state },
  {
    id: 'owners',
    header: 'Owners',
    fit: 'flex',
    cell: (s) => (s.owners.length === 0 ? '—' : s.owners.map((o) => `${o.name ?? '?'} (${o.pid})${o.guest === undefined ? '' : ` ${o.guest.id}`}`).join(', ')),
    text: (s) => s.owners.map((o) => o.name ?? '').join(' '),
  },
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

/** What a read shows before its rows: progress, a failure, the broker's state, the read's limits. */
function Preamble({ read, entry, again }: { readonly read: Read; readonly entry: Entry; readonly again: () => void }): React.ReactNode | undefined {
  if (read.answer === undefined) return <Notice tone={read.error === undefined ? 'info' : 'error'} live="status">{read.error ?? 'Reading from the node’s systems broker…'}</Notice>;
  const unavailable = unavailableOf(read.answer);
  if (unavailable !== undefined) {
    return (
      <Stack gap={8}>
        <Notice tone={unavailable.state === 'off' ? 'info' : 'warning'} title={unavailable.title}>
          {NO_VIEW[unavailable.state] ?? [unavailable.message, retryWords(unavailable.retryAt, unavailable.needsRetry)].filter(Boolean).join(' ')}
        </Notice>
        {unavailable.state === 'failed' ? <TryAgain entry={entry} onRetried={again} /> : null}
      </Stack>
    );
  }
  return undefined;
}

function Limits({ answer }: { readonly answer: unknown }) {
  const header = headerOf(answer);
  if (header.limitations.length === 0 && !header.partial) return null;
  return (
    <Notice tone="warning" title={header.partial ? 'Partial read' : 'Read limits'}>
      {header.limitations.join(' ')}
    </Notice>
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
          {commandLines ? null : <Notice tone="info">{COMMAND_LINES_OFF}</Notice>}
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
      <SectionCard title="Processes" meta={`on node ${typeof a.node === 'string' ? a.node : ''}, by their control group`}>
        {commandLines ? null : <Notice tone="info">{COMMAND_LINES_OFF}</Notice>}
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
 * Refresh. The broker starts only for these reads, never for an agent.
 */
export function HostTab({ entry }: { readonly entry: Entry }) {
  const node = entry.type === RESOURCE_KEYS.node;
  const [view, setView] = useState<string>(NODE_VIEWS[0].value);
  const action = node ? view : 'host-view';
  const read = useHostRead(entry, action);
  const preamble = Preamble({ read, entry, again: read.refresh });
  return (
    <Stack gap={12}>
      <Stack direction="row" gap={8} align="center">
        {node ? <SegmentedControl label="View" options={NODE_VIEWS.map(({ value, label }) => ({ value, label }))} value={view} onValueChange={setView} /> : null}
        <Button size="row" variant="ghost" icon="refresh" {...(read.busy ? { disabledReason: 'Reading…' } : {})} onClick={read.refresh}>
          Refresh
        </Button>
      </Stack>
      {preamble ?? (
        <>
          {read.error === undefined ? null : <Notice tone="error">{read.error}</Notice>}
          <Limits answer={read.answer} />
          {node ? <NodeView action={action} answer={read.answer} /> : <GuestView answer={read.answer} />}
        </>
      )}
    </Stack>
  );
}

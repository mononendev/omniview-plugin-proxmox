import { DataTable, LineChart, Notice, SectionCard, Stack, StatStrip, type DataTableColumn, type LineChartSeries, type StatItem } from '@omniviewdev/kit';
import { callAction, jsonToValue, valueToJSON } from '@omniviewdev/runtime/ui/v2';
import { useCallback, useEffect, useState } from 'react';

import { retryWords, TryAgain } from '../broker/retry';
import { useBrokerChanged } from '../broker/events';
import { pauseAfter, readFailureOf, type ReadFailure } from '../broker/readFailure';
import { Canceled, KeptLine, ReadFailureNotice, Starting } from '../broker/start';
import { stopsPolling } from '../broker/state';
import { PLUGIN_ID, RESOURCE_KEYS } from '../constants';
import type { Entry } from '../data/entries';
import { formatBytes, formatPercent } from '../utils/format';

import { appendSample, EMPTY_HISTORY, liveOf, NO_VALUES, seriesPoints, type DiskRow, type GuestLive, type IORow, type LinkRow, type LiveAnswer, type LiveHistory, type NodeLive, type SensorRow } from './model';

/** How often the open tab asks for values: the backend's floor. */
export const POLL_MS = 2_000;

/** The types with a Live tab. */
export const LIVE_TYPES: ReadonlySet<string> = new Set([RESOURCE_KEYS.node, RESOURCE_KEYS.virtualMachine, RESOURCE_KEYS.container]);

type LiveRead = { readonly answer?: LiveAnswer | undefined; readonly error?: ReadFailure | undefined; readonly silentSince?: number | undefined; readonly silentSeconds?: number | undefined; readonly history: LiveHistory; readonly again?: () => void };

/**
 * Polls the `live` action every 2 s while the tab is open and the window visible. It stops when the broker is off or not bundled, since nothing changes until the configuration does, and when a failed start
 * waits for the person's Try again (`again` polls anew). A failed read is shown and the next poll tries again; a failed start that may pass is answered by the backend without a new start until its delay passed.
 */
export function useLive(entry: Entry): LiveRead {
  const kind = entry.type === RESOURCE_KEYS.node ? 'node' : 'guest';
  const [target] = useState(() => ({ route: entry.record.route, reference: entry.record.record.reference }));
  const [read, setRead] = useState<LiveRead>({ history: EMPTY_HISTORY });
  const [round, setRound] = useState(0);
  useEffect(() => {
    const abort = new AbortController();
    let timer: number | undefined;
    // While the broker starts the page keeps asking, also when its window is hidden: the plugin holds a start for a person who left only for a moment, and asking is what says that someone still wants it.
    let starting = false;
    let failures = 0;
    const poll = async () => {
      if (document.visibilityState === 'visible' || starting) {
        try {
          const value = await callAction({ pluginID: PLUGIN_ID, request: { route: target.route, action: 'live', input: jsonToValue({}), reference: target.reference }, signal: abort.signal });
          if (abort.signal.aborted) return;
          const answer = liveOf(valueToJSON(value), kind);
          setRead((previous) => ({ answer, history: answer.kind === 'none' ? previous.history : appendSample(previous.history, answer) }));
          failures = 0;
          starting = answer.kind === 'none' && answer.broker.state === 'starting';
          if (answer.kind === 'none' && stopsPolling(answer.broker)) return;
        } catch (failure) {
          if (abort.signal.aborted) return;
          const failed = readFailureOf(failure);
          failures += 1;
          setRead((previous) => {
            const since = previous.silentSince ?? Date.now();
            return { ...previous, error: failed, silentSince: since, silentSeconds: Math.max(1, Math.round((Date.now() - since) / 1000)) };
          });
          // A refusal is not asked again; a cause that passes is, with growing pauses, and while a start is shown at its own pace.
          if (!failed.passing) return;
          timer = window.setTimeout(() => void poll(), starting ? POLL_MS : pauseAfter(failures));
          return;
        }
      }
      timer = window.setTimeout(() => void poll(), POLL_MS);
    };
    void poll();
    return () => {
      abort.abort();
      window.clearTimeout(timer);
    };
  }, [target, kind, round]);
  const again = useCallback(() => setRound((n) => n + 1), []);
  useBrokerChanged(target.route.connection, String(entry.data.node ?? ''), again);
  return { ...read, again };
}

const rate = (value: number | undefined): string | undefined => (value === undefined ? undefined : `${formatBytes(value)}/s`);
const ratio = (value: number | undefined): string | undefined => (value === undefined ? undefined : formatPercent(value));
const ms = (seconds: number | undefined): string | undefined => (seconds === undefined ? undefined : `${(seconds * 1000).toFixed(1)} ms`);
const bytes = (value: number | 'unlimited' | undefined): string | undefined => (value === undefined ? undefined : value === 'unlimited' ? 'no limit' : formatBytes(value));

function chart(history: LiveHistory, lines: ReadonlyArray<{ readonly key: string; readonly label: string; readonly tone: LineChartSeries['tone']; readonly area?: true }>): readonly LineChartSeries[] {
  return lines.flatMap((line) => {
    const points = seriesPoints(history, line.key);
    return points.some((point) => point.value !== null) ? [{ id: line.key, label: line.label, tone: line.tone, points, ...(line.area ? { area: true } : {}) }] : [];
  });
}

/**
 * The Live tab of a node, a virtual machine and a container: what the node's systems broker measures now, sampled every 2 s while the tab is open, with the node's own time. It is a series of its own
 * beside the Metrics tab's RRD history and never joined with it; the charts hold only the samples since the tab opened, and a new broker run starts them again.
 */
export function LiveTab({ entry }: { readonly entry: Entry }) {
  const { answer, error, history, again, silentSeconds } = useLive(entry);
  const head = <Notice tone="info">Live samples from the node’s systems broker every 2 s, since you opened this tab, at the node’s time. They are not the Proxmox RRD history of the Metrics tab.</Notice>;
  let body;
  if (answer === undefined) {
    body = error === undefined ? <Notice tone="info" live="status">Reading live values…</Notice> : <ReadFailureNotice failure={error} onTryAgain={() => again?.()} />;
  } else if (answer.kind === 'none') {
    body = (
      <Stack gap={8}>
        {answer.broker.state === 'starting' ? (
          <Starting entry={entry} broker={answer.broker} onCanceled={() => again?.()} silentSeconds={error === undefined ? undefined : silentSeconds} />
        ) : answer.broker.canceled ? (
          <Canceled entry={entry} broker={answer.broker} onRetried={() => again?.()} />
        ) : (
          <>
            <Notice tone={answer.brokerState === 'off' ? 'info' : 'warning'} title={answer.failure?.title ?? 'No live values'}>
              {NO_VALUES[answer.brokerState] ?? [answer.failure?.message, answer.failure?.suggestion, retryWords(answer.retryAt, answer.needsRetry)].filter(Boolean).join(' ')}
            </Notice>
            {answer.brokerState === 'failed' && again !== undefined ? <TryAgain entry={entry} onRetried={again} /> : null}
          </>
        )}
        <KeptLine broker={answer.broker} />
      </Stack>
    );
  } else {
    body = (
      <Stack gap={12}>
        <KeptLine broker={answer.broker} />
        {answer.kind === 'node' ? <NodeValues live={answer} history={history} /> : <GuestValues live={answer} history={history} />}
      </Stack>
    );
  }
  return (
    <Stack gap={12} pad={12}>
      {head}
      {error !== undefined && answer !== undefined && !(answer.kind === 'none' && answer.broker.state === 'starting') ? <ReadFailureNotice failure={error} title="The last read failed" onTryAgain={() => again?.()} /> : null}
      {body}
    </Stack>
  );
}

const DISK_COLUMNS: ReadonlyArray<DataTableColumn<DiskRow>> = [
  { id: 'name', header: 'Disk', fit: 'id', cell: (d) => d.name, text: (d) => d.name, sortKey: (d) => d.name },
  { id: 'read', header: 'Read', fit: 'fixed', width: 110, align: 'end', cell: (d) => rate(d.readBytesPerSecond) ?? '—', sortKey: (d) => d.readBytesPerSecond, sortKind: 'number' },
  { id: 'write', header: 'Write', fit: 'fixed', width: 110, align: 'end', cell: (d) => rate(d.writeBytesPerSecond) ?? '—', sortKey: (d) => d.writeBytesPerSecond, sortKind: 'number' },
  { id: 'readLatency', header: 'Read latency', fit: 'fixed', width: 110, align: 'end', cell: (d) => ms(d.readLatencySeconds) ?? '—' },
  { id: 'writeLatency', header: 'Write latency', fit: 'fixed', width: 110, align: 'end', cell: (d) => ms(d.writeLatencySeconds) ?? '—' },
  { id: 'busy', header: 'Busy', fit: 'fixed', width: 80, align: 'end', cell: (d) => ratio(d.busy) ?? '—', sortKey: (d) => d.busy, sortKind: 'number' },
];

const LINK_COLUMNS: ReadonlyArray<DataTableColumn<LinkRow>> = [
  { id: 'name', header: 'Interface', fit: 'id', cell: (l) => l.name, text: (l) => l.name, sortKey: (l) => l.name },
  { id: 'state', header: 'State', fit: 'fixed', width: 70, cell: (l) => (l.up ? 'up' : 'down') },
  { id: 'rx', header: 'In', fit: 'fixed', width: 110, align: 'end', cell: (l) => rate(l.rxBytesPerSecond) ?? '—', sortKey: (l) => l.rxBytesPerSecond, sortKind: 'number' },
  { id: 'tx', header: 'Out', fit: 'fixed', width: 110, align: 'end', cell: (l) => rate(l.txBytesPerSecond) ?? '—', sortKey: (l) => l.txBytesPerSecond, sortKind: 'number' },
  { id: 'errors', header: 'Errors', fit: 'fixed', width: 80, align: 'end', cell: (l) => (l.errors === undefined ? '—' : String(l.errors)), sortKey: (l) => l.errors, sortKind: 'number' },
  { id: 'drops', header: 'Drops', fit: 'fixed', width: 80, align: 'end', cell: (l) => (l.drops === undefined ? '—' : String(l.drops)), sortKey: (l) => l.drops, sortKind: 'number' },
];

const SENSOR_COLUMNS: ReadonlyArray<DataTableColumn<SensorRow>> = [
  { id: 'name', header: 'Sensor', fit: 'id', cell: (s) => `${s.chip} ${s.label}`.trim(), text: (s) => `${s.chip} ${s.label}`.trim() },
  { id: 'kind', header: 'Kind', fit: 'fixed', width: 110, cell: (s) => s.kind },
  { id: 'value', header: 'Value', fit: 'fixed', width: 90, align: 'end', cell: (s) => s.value.toFixed(1) },
  { id: 'critical', header: 'Critical', fit: 'fixed', width: 90, align: 'end', cell: (s) => (s.critical === undefined ? '—' : s.critical.toFixed(1)) },
  { id: 'alarm', header: 'Alarm', fit: 'fixed', width: 70, cell: (s) => (s.alarm === undefined ? '—' : s.alarm ? 'yes' : 'no') },
];

const IO_COLUMNS: ReadonlyArray<DataTableColumn<IORow>> = [
  { id: 'device', header: 'Device', fit: 'id', cell: (d) => d.device, text: (d) => d.device },
  { id: 'read', header: 'Read', fit: 'fixed', width: 110, align: 'end', cell: (d) => rate(d.readBytesPerSecond) ?? '—' },
  { id: 'write', header: 'Write', fit: 'fixed', width: 110, align: 'end', cell: (d) => rate(d.writeBytesPerSecond) ?? '—' },
  { id: 'reads', header: 'Reads/s', fit: 'fixed', width: 90, align: 'end', cell: (d) => (d.readsPerSecond === undefined ? '—' : d.readsPerSecond.toFixed(1)) },
  { id: 'writes', header: 'Writes/s', fit: 'fixed', width: 90, align: 'end', cell: (d) => (d.writesPerSecond === undefined ? '—' : d.writesPerSecond.toFixed(1)) },
];

function NodeValues({ live, history }: { readonly live: NodeLive; readonly history: LiveHistory }) {
  const { memory, cpu, pressure } = live;
  const used = memory.totalBytes !== undefined && memory.availableBytes !== undefined ? memory.totalBytes - memory.availableBytes : undefined;
  const items: StatItem[] = [
    { label: 'CPU', value: ratio(cpu.used), note: `IO wait ${ratio(cpu.ioWait) ?? '—'} · steal ${ratio(cpu.steal) ?? '—'}` },
    { label: 'Memory used', value: used === undefined ? undefined : formatBytes(used), note: memory.totalBytes === undefined ? undefined : `of ${formatBytes(memory.totalBytes)}` },
    { label: 'ZFS cache', value: memory.zfsCacheBytes === undefined ? undefined : formatBytes(memory.zfsCacheBytes), note: memory.zfsReclaimableBytes === undefined ? undefined : `${formatBytes(memory.zfsReclaimableBytes)} can be freed · hits ${ratio(memory.zfsHitRatio) ?? '—'}` },
    { label: 'Pressure', value: ratio(pressure.cpuSome), note: `CPU · memory ${ratio(pressure.memorySome) ?? '—'} · IO ${ratio(pressure.ioSome) ?? '—'}` },
    { label: 'Clock', value: live.clock === undefined ? undefined : live.clock.synchronized ? 'synchronized' : 'not synchronized', note: ms(live.clock?.maxErrorSeconds) === undefined ? undefined : `max error ${ms(live.clock?.maxErrorSeconds)}` },
  ];
  return (
    <Stack gap={12}>
      {live.unavailable.length === 0 ? null : <Notice tone="info" title="Not available on this node">{live.unavailable.join(' · ')}</Notice>}
      <StatStrip label="Now" items={items} />
      <SectionCard title="CPU" meta="since this tab opened" pad>
        <LineChart label="CPU, live" series={chart(history, [{ key: 'cpu', label: 'Used', tone: 'blue', area: true }, { key: 'ioWait', label: 'IO wait', tone: 'warning' }])} format={formatPercent} min={0} />
      </SectionCard>
      <SectionCard title="Memory" meta="since this tab opened" pad>
        <LineChart label="Memory, live" series={chart(history, [{ key: 'memoryUsed', label: 'Used, ZFS cache counted', tone: 'blue', area: true }, { key: 'memoryUsedWithoutZfsCache', label: 'Used, freeable ZFS cache left out', tone: 'success' }])} format={formatBytes} min={0} />
      </SectionCard>
      <SectionCard title="Pressure" meta="share of time tasks stalled" pad>
        <LineChart label="Pressure, live" series={chart(history, [{ key: 'cpuPressure', label: 'CPU', tone: 'blue' }, { key: 'memoryPressure', label: 'Memory', tone: 'warning' }, { key: 'ioPressure', label: 'IO', tone: 'red' }])} format={formatPercent} min={0} />
      </SectionCard>
      <SectionCard title="Disks" meta="latency per completed request">
        <DataTable label="Disks" rows={live.disks} getRowKey={(d) => d.name} columns={DISK_COLUMNS} maxHeight={320} />
      </SectionCard>
      <SectionCard title="Network" meta="errors and drops since the previous sample">
        <DataTable label="Network" rows={live.network} getRowKey={(l) => l.name} columns={LINK_COLUMNS} maxHeight={320} />
      </SectionCard>
      {live.sensors.length === 0 ? null : (
        <SectionCard title="Sensors">
          <DataTable label="Sensors" rows={live.sensors} getRowKey={(s) => s.id} columns={SENSOR_COLUMNS} maxHeight={320} />
        </SectionCard>
      )}
    </Stack>
  );
}

function GuestValues({ live, history }: { readonly live: GuestLive; readonly history: LiveHistory }) {
  if (!live.running) return <Notice tone="info">{`The guest does not run on ${live.node || 'its node'} now, so it has no live values.`}</Notice>;
  const { cpu, memory, pressure } = live;
  const items: StatItem[] = [
    { label: 'CPU', value: cpu.usedCores === undefined ? undefined : `${cpu.usedCores.toFixed(2)} cores`, note: cpu.limitCores === undefined ? 'no CPU limit' : `limit ${cpu.limitCores.toFixed(2)} cores · throttled ${ratio(cpu.throttledPeriods) ?? '—'} of periods` },
    { label: 'Memory', value: memory.currentBytes === undefined ? undefined : formatBytes(memory.currentBytes), note: `limit ${bytes(memory.maxBytes) ?? '—'} · page cache ${bytes(memory.fileBytes) ?? '—'}` },
    { label: 'OOM kills', value: memory.oomKillsSinceStart, note: memory.oomKills === undefined ? undefined : `${memory.oomKills} since the previous sample` },
    { label: 'Tasks', value: live.tasks?.current, note: live.tasks === undefined ? undefined : `limit ${live.tasks.max === 'unlimited' ? 'none' : (live.tasks.max ?? '—')}` },
    { label: 'Pressure', value: ratio(pressure.cpuSome), note: `CPU · memory ${ratio(pressure.memorySome) ?? '—'} · IO ${ratio(pressure.ioSome) ?? '—'}` },
  ];
  return (
    <Stack gap={12}>
      <StatStrip label="Now" items={items} />
      <SectionCard title="CPU" meta="cores used, since this tab opened" pad>
        <LineChart label="CPU cores, live" series={chart(history, [{ key: 'cores', label: 'Cores', tone: 'blue', area: true }])} format={(v) => v.toFixed(2)} min={0} />
      </SectionCard>
      <SectionCard title="Memory" meta="since this tab opened" pad>
        <LineChart label="Memory, live" series={chart(history, [{ key: 'memory', label: 'In use', tone: 'blue', area: true }])} format={formatBytes} min={0} />
      </SectionCard>
      <SectionCard title="Block I/O" meta="submitted by the guest's tasks; ZFS, kernel RBD and network storage are not counted">
        {live.ioAvailable ? <DataTable label="Block I/O" rows={live.io} getRowKey={(d) => d.device} columns={IO_COLUMNS} maxHeight={240} /> : <Notice tone="info">The node does not account block I/O for this guest’s group.</Notice>}
      </SectionCard>
    </Stack>
  );
}

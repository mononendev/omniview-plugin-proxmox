import type { LineChartPoint, LineChartSeries, StatItem } from '@omniviewdev/kit';
import type { SignalQuery, SignalResult, SignalSubjectRequest } from '@omniviewdev/runtime/ui/v2';

import { RESOURCE_KEYS } from '../constants';
import type { Entry } from '../data/entries';
import { formatBytes, formatPercent } from '../utils/format';

// The metrics of a node, a virtual machine and a container: the backend's signals (native, plugin `proxmox`), read through the host's `useSignalQuery`. CPU and IO wait are ratios 0 to 1; memory, root file system and
// disk figures are bytes; network and disk I/O are bytes a second; load is a count.

type Status = SignalResult['status'];

/** The metrics a node serves. */
export const NODE_METRICS = ['cpu', 'iowait', 'memory', 'memory_total', 'rootfs', 'rootfs_total', 'net_in', 'net_out', 'load'] as const;
/** The metrics a virtual machine and a container serve. */
export const GUEST_METRICS = ['cpu', 'memory', 'memory_total', 'net_in', 'net_out', 'disk_read', 'disk_write'] as const;

/** The types that have metrics. */
export const METRIC_TYPES: ReadonlySet<string> = new Set([RESOURCE_KEYS.node, RESOURCE_KEYS.virtualMachine, RESOURCE_KEYS.container]);

export const metricIdsOf = (type: string): readonly string[] => (type === RESOURCE_KEYS.node ? NODE_METRICS : GUEST_METRICS);

/** What a person reads for each metric. */
const METRIC_LABELS: Readonly<Record<string, string>> = {
  cpu: 'CPU',
  iowait: 'IO wait',
  memory: 'Memory used',
  memory_total: 'Memory total',
  rootfs: 'Root disk used',
  rootfs_total: 'Root disk size',
  net_in: 'Network in',
  net_out: 'Network out',
  load: 'Load',
  disk_read: 'Disk read',
  disk_write: 'Disk write',
};

const MINUTE = 60 * 1000;
const HOUR = 60 * MINUTE;

/** How often the current figures are read again: the RRD holds a sample a minute. */
export const CURRENT_INTERVAL_MS = MINUTE;

/** The history windows a person chooses between, each on the step of the RRD archive that holds it: a minute for the hour, 30 minutes for the day, 3 hours for the week. */
export const RANGES = [
  { value: '1h', label: '1 hour', durationMs: HOUR, stepMs: MINUTE },
  { value: '1d', label: '1 day', durationMs: 24 * HOUR, stepMs: 30 * MINUTE },
  { value: '1w', label: '1 week', durationMs: 7 * 24 * HOUR, stepMs: 3 * HOUR },
] as const;

export type RangeId = (typeof RANGES)[number]['value'];

/** The subject of a signal read: the record's own reference and route, never anything rebuilt from its body. */
export function signalSubject({ record }: Entry): SignalSubjectRequest {
  const { address, incarnation } = record.record.reference;
  return { route: record.route, reference: typeof incarnation === 'string' ? { address, incarnation } : { address } };
}

/** Why a metric has no value, in words: what the backend's status says of a Proxmox read. */
export function reasonOf(status: Status, entry: Entry): string {
  switch (status) {
    case 'denied':
      return entry.type === RESOURCE_KEYS.node
        ? `The API token may not read this node's metrics: it needs Sys.Audit on /nodes/${entry.id.replace(/^node\//, '')}.`
        : `The API token may not read this guest's metrics: it needs VM.Audit on /vms/${entry.id.replace(/^(qemu|lxc)\//, '')}.`;
    case 'ok':
    case 'missing':
      return 'Proxmox VE has recorded no sample.';
    case 'unsupported':
      return 'Proxmox VE does not record this metric here.';
    case 'failed':
      return 'Proxmox VE did not answer.';
    default:
      return 'Could not be read.';
  }
}

/** What the current read says: the latest value of each metric, and why the others have none. A metric that has not been answered yet is in neither. */
export type CurrentFigures = { readonly values: ReadonlyMap<string, number>; readonly missing: ReadonlyMap<string, Status> };

/** The current figures of a subject. With live metrics off, the last values this window read stand in. */
export function currentFigures(query: Pick<SignalQuery, 'resultOf' | 'lastOf' | 'off'>, subject: SignalSubjectRequest, ids: readonly string[]): CurrentFigures {
  const values = new Map<string, number>();
  const missing = new Map<string, Status>();
  for (const id of ids) {
    const result = query.resultOf(subject, id) ?? (query.off ? query.lastOf(subject, id)?.result : undefined);
    if (result === undefined) continue;
    const value = result.status === 'ok' ? result.series[0]?.values[0] : undefined;
    if (typeof value === 'number' && Number.isFinite(value)) values.set(id, value);
    else missing.set(id, result.status);
  }
  return { values, missing };
}

/** The metrics without a value, by reason: one sentence for each reason, which names its metrics. */
export function missingWords(missing: ReadonlyMap<string, Status>, entry: Entry): string | undefined {
  const byReason = new Map<string, string[]>();
  for (const [id, status] of missing) {
    const reason = reasonOf(status, entry);
    byReason.set(reason, [...(byReason.get(reason) ?? []), METRIC_LABELS[id] ?? id]);
  }
  return byReason.size === 0 ? undefined : [...byReason].map(([reason, labels]) => `${labels.join(', ')}: ${reason}`).join(' ');
}

const MISSING = '–';

export const formatSize = (value: number | undefined): string => (value === undefined ? MISSING : formatBytes(value));
export const formatRate = (value: number | undefined): string => (value === undefined ? MISSING : `${formatBytes(value)}/s`);
export const formatLoad = (value: number | undefined): string => (value === undefined ? MISSING : value.toFixed(2));
export const formatRatio = (value: number | undefined): string => (value === undefined ? MISSING : formatPercent(value));

function usage(used: number | undefined, total: number | undefined): number | undefined {
  return used === undefined || total === undefined || total === 0 ? undefined : used / total;
}

function toneOf(fraction: number | undefined): StatItem['tone'] {
  if (fraction === undefined) return undefined;
  return fraction >= 0.85 ? 'error' : fraction >= 0.6 ? 'warning' : undefined;
}

const sizeOf = (used: number | undefined, total: number | undefined): string => (used === undefined ? MISSING : `${formatBytes(used)}${total === undefined ? '' : ` / ${formatBytes(total)}`}`);

/** The figures that sum the object up, in a row: current CPU and memory use, then what a node or a guest adds. A metric without a value is a dash, never zero. */
export function statItems(type: string, values: ReadonlyMap<string, number>): readonly StatItem[] {
  const get = (id: string) => values.get(id);
  const cpu = get('cpu');
  const memory = usage(get('memory'), get('memory_total'));
  const items: StatItem[] = [
    { label: 'CPU', value: formatRatio(cpu), tone: toneOf(cpu) },
    { label: 'Memory', value: formatRatio(memory), note: sizeOf(get('memory'), get('memory_total')), tone: toneOf(memory) },
  ];
  if (type === RESOURCE_KEYS.node) {
    const root = usage(get('rootfs'), get('rootfs_total'));
    items.push(
      { label: 'Root disk', value: formatRatio(root), note: sizeOf(get('rootfs'), get('rootfs_total')), tone: toneOf(root) },
      { label: 'Load', value: formatLoad(get('load')), note: `IO wait ${formatRatio(get('iowait'))}` },
    );
  } else {
    items.push(
      { label: 'Network', value: formatRate(get('net_in')), note: `in · out ${formatRate(get('net_out'))}` },
      { label: 'Disk I/O', value: formatRate(get('disk_read')), note: `read · write ${formatRate(get('disk_write'))}` },
    );
  }
  return items;
}

/** One chart of the history: what it shows, its lines and how a value on its axis reads. */
export type ChartSpec = {
  readonly id: string;
  readonly title: string;
  readonly lines: ReadonlyArray<{ readonly metric: string; readonly label: string; readonly tone: LineChartSeries['tone']; readonly area?: true; readonly dashed?: true }>;
  readonly format: (value: number) => string;
  readonly min?: number;
};

/** The charts of a type, in the order they are drawn. */
export function chartSpecs(type: string): readonly ChartSpec[] {
  const node = type === RESOURCE_KEYS.node;
  return [
    {
      id: 'cpu',
      title: 'CPU',
      lines: node ? [{ metric: 'cpu', label: 'CPU', tone: 'blue', area: true }, { metric: 'iowait', label: 'IO wait', tone: 'warning' }] : [{ metric: 'cpu', label: 'CPU', tone: 'blue', area: true }],
      format: formatPercent,
      min: 0,
    },
    { id: 'memory', title: 'Memory', lines: [{ metric: 'memory', label: 'Used', tone: 'blue', area: true }, { metric: 'memory_total', label: 'Total', tone: 'muted', dashed: true }], format: formatBytes, min: 0 },
    { id: 'network', title: 'Network', lines: [{ metric: 'net_in', label: 'In', tone: 'success' }, { metric: 'net_out', label: 'Out', tone: 'warning' }], format: (value) => `${formatBytes(value)}/s`, min: 0 },
    node
      ? { id: 'load', title: 'Load average', lines: [{ metric: 'load', label: 'Load', tone: 'info' }], format: (value) => value.toFixed(2), min: 0 }
      : { id: 'disk', title: 'Disk I/O', lines: [{ metric: 'disk_read', label: 'Read', tone: 'success' }, { metric: 'disk_write', label: 'Write', tone: 'warning' }], format: (value) => `${formatBytes(value)}/s`, min: 0 },
  ];
}

/** The points of a range answer, in epoch milliseconds: a `null` value stays a gap, and a value the source gave no time has no place on a chart. */
export function pointsOf(result: SignalResult | undefined): readonly LineChartPoint[] {
  const series = result?.status === 'ok' ? result.series[0] : undefined;
  if (series === undefined) return [];
  return series.times.flatMap((time, at): LineChartPoint[] => (time === null ? [] : [{ timeMs: time / 1000, value: series.values[at] ?? null }]));
}

/** The lines of a chart that the host answered with values; a line that was refused or holds only gaps is left out. */
export function chartSeries(spec: ChartSpec, pointsOfMetric: (metric: string) => readonly LineChartPoint[]): readonly LineChartSeries[] {
  return spec.lines.flatMap((line): LineChartSeries[] => {
    const points = pointsOfMetric(line.metric);
    if (!points.some((point) => point.value !== null)) return [];
    return [{ id: line.metric, label: line.label, tone: line.tone, points, ...(line.area === undefined ? {} : { area: line.area }), ...(line.dashed === undefined ? {} : { dashed: line.dashed }) }];
  });
}

/** Why a chart has no line: the reason of the first of its metrics that was not answered with values. */
export function chartReason(spec: ChartSpec, resultOf: (metric: string) => SignalResult | undefined, entry: Entry): string | undefined {
  for (const { metric } of spec.lines) {
    const result = resultOf(metric);
    if (result !== undefined && result.status !== 'ok') return reasonOf(result.status, entry);
  }
  return undefined;
}

/** The span the history covers: the first to the last instant of the grid the host answered on. */
export function spanOf(series: ReadonlyArray<readonly LineChartPoint[]>): { readonly startMs: number; readonly endMs: number } | undefined {
  let startMs = Infinity;
  let endMs = -Infinity;
  for (const points of series) {
    if (points.length === 0) continue;
    startMs = Math.min(startMs, points[0].timeMs);
    endMs = Math.max(endMs, points[points.length - 1].timeMs);
  }
  return startMs < endMs ? { startMs, endMs } : undefined;
}

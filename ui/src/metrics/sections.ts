import type { LineChartSeries, StatItem } from '@omniviewdev/kit';
import type { MetricTarget, PreparedMetricResult } from '@omniviewdev/runtime/ui/v2';

import { RESOURCE_KEYS } from '../constants';
import type { Entry } from '../data/entries';
import { formatBytes, formatPercent } from '../utils/format';

// The metrics of a node, a virtual machine and a container: the backend's finite catalog (source native, plugin `proxmox`), read through `useMetricObservation`. CPU and IO wait are ratios 0 to 1; memory, root
// file system and disk figures are bytes; network and disk I/O are bytes a second; load is a count.

/** The metrics a node serves. */
export const NODE_METRICS = ['cpu', 'iowait', 'memory', 'memory_total', 'rootfs', 'rootfs_total', 'net_in', 'net_out', 'load'] as const;
/** The metrics a virtual machine and a container serve. */
export const GUEST_METRICS = ['cpu', 'memory', 'memory_total', 'net_in', 'net_out', 'disk_read', 'disk_write'] as const;

/** The types that have metrics. */
export const METRIC_TYPES: ReadonlySet<string> = new Set([RESOURCE_KEYS.node, RESOURCE_KEYS.virtualMachine, RESOURCE_KEYS.container]);

export const metricIdsOf = (type: string): readonly string[] => (type === RESOURCE_KEYS.node ? NODE_METRICS : type === RESOURCE_KEYS.task ? [] : GUEST_METRICS);

/** The history windows a person chooses between. */
export const RANGES = [
  { value: '1h', label: '1 hour', durationMs: 60 * 60 * 1000 },
  { value: '1d', label: '1 day', durationMs: 24 * 60 * 60 * 1000 },
  { value: '1w', label: '1 week', durationMs: 7 * 24 * 60 * 60 * 1000 },
] as const;

export type RangeId = (typeof RANGES)[number]['value'];

/** The target of a metric read: the record's own key, reference and route, never anything rebuilt from its body. */
export function metricTarget({ record }: Entry): MetricTarget {
  return { token: record.key, reference: { address: record.record.reference.address, incarnation: record.record.reference.incarnation ?? null }, route: record.route };
}

const MISSING = '–';

export const formatSize = (value: number | undefined): string => (value === undefined ? MISSING : formatBytes(value));
export const formatRate = (value: number | undefined): string => (value === undefined ? MISSING : `${formatBytes(value)}/s`);
export const formatLoad = (value: number | undefined): string => (value === undefined ? MISSING : value.toFixed(2));
export const formatRatio = (value: number | undefined): string => (value === undefined ? MISSING : formatPercent(value));

/** The latest value of each metric: a result that is not `ok` has none, which the page says as a dash and never as zero. */
export function currentValues(results: readonly PreparedMetricResult[]): ReadonlyMap<string, number> {
  const values = new Map<string, number>();
  for (const result of results) {
    if (result.status === 'ok' && result.value !== null && Number.isFinite(result.value)) values.set(result.metricID, result.value);
  }
  return values;
}

function usage(used: number | undefined, total: number | undefined): number | undefined {
  return used === undefined || total === undefined || total === 0 ? undefined : used / total;
}

function toneOf(fraction: number | undefined): StatItem['tone'] {
  if (fraction === undefined) return undefined;
  return fraction >= 0.85 ? 'error' : fraction >= 0.6 ? 'warning' : undefined;
}

const sizeOf = (used: number | undefined, total: number | undefined): string => (used === undefined ? MISSING : `${formatBytes(used)}${total === undefined ? '' : ` / ${formatBytes(total)}`}`);

/** The figures that sum the object up, in a row: current CPU and memory use, then what a node or a guest adds. */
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

const percent = (value: number): string => formatPercent(value);

/** The charts of a type, in the order they are drawn. */
export function chartSpecs(type: string): readonly ChartSpec[] {
  const node = type === RESOURCE_KEYS.node;
  return [
    {
      id: 'cpu',
      title: 'CPU',
      lines: node ? [{ metric: 'cpu', label: 'CPU', tone: 'blue', area: true }, { metric: 'iowait', label: 'IO wait', tone: 'warning' }] : [{ metric: 'cpu', label: 'CPU', tone: 'blue', area: true }],
      format: percent,
      min: 0,
    },
    { id: 'memory', title: 'Memory', lines: [{ metric: 'memory', label: 'Used', tone: 'blue', area: true }, { metric: 'memory_total', label: 'Total', tone: 'muted', dashed: true }], format: formatBytes, min: 0 },
    { id: 'network', title: 'Network', lines: [{ metric: 'net_in', label: 'In', tone: 'success' }, { metric: 'net_out', label: 'Out', tone: 'warning' }], format: (value) => `${formatBytes(value)}/s`, min: 0 },
    node
      ? { id: 'load', title: 'Load average', lines: [{ metric: 'load', label: 'Load', tone: 'info' }], format: (value) => value.toFixed(2), min: 0 }
      : { id: 'disk', title: 'Disk I/O', lines: [{ metric: 'disk_read', label: 'Read', tone: 'success' }, { metric: 'disk_write', label: 'Write', tone: 'warning' }], format: (value) => `${formatBytes(value)}/s`, min: 0 },
  ];
}

/** The series of a chart that the host answered with points; a line that was refused or holds only gaps is left out. */
export function chartSeries(spec: ChartSpec, results: readonly PreparedMetricResult[]): readonly LineChartSeries[] {
  return spec.lines.flatMap((line): LineChartSeries[] => {
    const result = results.find((candidate) => candidate.metricID === line.metric && candidate.status === 'ok');
    if (result === undefined || !result.points.some((point) => point.value !== null)) return [];
    return [{ id: line.metric, label: line.label, tone: line.tone, points: result.points, ...(line.area === undefined ? {} : { area: line.area }), ...(line.dashed === undefined ? {} : { dashed: line.dashed }) }];
  });
}

/** The first failure the host reports for a metric, in its words: a missing `Sys.Audit` privilege, say. */
export function failureOf(results: readonly PreparedMetricResult[]): string | undefined {
  const failed = results.find((result) => result.status !== 'ok' && result.message !== '');
  return failed?.message;
}

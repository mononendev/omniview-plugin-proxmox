import type { StatItem } from '@omniviewdev/kit';
import type { DetailListRow, DetailSection } from '@omniviewdev/runtime/ui/pages/v1';

import { objectRef } from '../kinds/sections';
import { none, RATIO_COLUMN_WIDTH, ratioCell, statusCell, USAGE_THRESHOLDS } from '../kinds/cells';
import { RESOURCE_KEYS } from '../constants';
import { type CephStatusSummary } from '../utils/cephStatus';
import type { ClusterOverview, GuestBreakdown, GuestLoad, Issue } from '../utils/clusterOverview';
import type { Capacity } from '../utils/clusterSummary';
import { formatBytes, formatDuration, statusRole } from '../utils/format';

// The sections of a connection's overview (its `home`): what the old Summary page showed, as the host's typed sections. Everything comes from the four watched `/cluster/resources` types, plus `ceph status`
// on clusters where connecting found Ceph.

const percent = (fraction: number): number => Math.round(fraction * 100);

export const capacityText = ({ used, total }: Capacity): string => `${formatBytes(used)} of ${formatBytes(total)}`;

const CEPH_THRESHOLDS = [
  { at: 0.75, tone: 'warning' },
  { at: 0.85, tone: 'error' },
] as const;

const fractionOf = ({ used, total }: Capacity): number | undefined => (total > 0 ? used / total : undefined);

function toneOf(fraction: number | undefined, thresholds: readonly { readonly at: number; readonly tone: string }[]): StatItem['tone'] {
  if (fraction === undefined) return undefined;
  const hit = [...thresholds].reverse().find((threshold) => fraction >= threshold.at);
  return hit === undefined ? undefined : (hit.tone as StatItem['tone']);
}

/** The words under a connection's figures: what is wrong, or that nothing is. */
export function issueRows(issues: readonly Issue[]): readonly DetailListRow[] {
  return issues.map((issue, index) => ({
    id: `${index}:${issue.message}`,
    lead: { kind: 'status', label: issue.severity === 'danger' ? 'Error' : 'Warning', role: issue.severity === 'danger' ? 'error' : 'attention' },
    title: { kind: 'text', text: issue.message },
  }));
}

export const ALL_WELL = 'All nodes online, all storage available and under 85 % full, every guest running or stopped.';

function guestParts(guests: GuestBreakdown): string {
  const parts = [`${guests.stopped} stopped`];
  if (guests.other > 0) parts.push(`${guests.other} other`);
  if (guests.templates > 0) parts.push(`${guests.templates} ${guests.templates === 1 ? 'template' : 'templates'}`);
  return parts.join(' · ');
}

function cephNote(ceph: CephStatusSummary): string {
  const { osds, monitors, io } = ceph;
  const parts: string[] = [];
  if (osds) parts.push(`${osds.up}/${osds.total} OSDs up, ${osds.in} in`);
  if (monitors) parts.push(`${monitors.inQuorum.length}/${monitors.total} mons in quorum`);
  if (io && (io.readBytes > 0 || io.writeBytes > 0)) parts.push(`${formatBytes(io.readBytes)}/s rd, ${formatBytes(io.writeBytes)}/s wr`);
  return parts.join(' · ');
}

/** The capacity figures: CPU, memory, storage and, where there is Ceph, Ceph. A figure that is not measured (nothing online) is absent, never a zero. */
export function capacityStats(overview: ClusterOverview, ceph: CephStatusSummary | undefined): readonly StatItem[] {
  const { summary, allocated, storage } = overview;
  const storageFraction = fractionOf(storage);
  const cephFraction = ceph?.capacity === undefined ? undefined : fractionOf(ceph.capacity);
  const items: StatItem[] = [
    {
      label: 'CPU',
      value: summary.cpu === undefined ? null : `${percent(summary.cpu)} %`,
      note: `${summary.cores.used.toFixed(1)} of ${summary.cores.total} cores busy · ${allocated.vcpus} vCPUs on running guests${summary.cores.total > 0 ? ` (${(allocated.vcpus / summary.cores.total).toFixed(1)}× cores)` : ''}`,
      tone: toneOf(summary.cpu, USAGE_THRESHOLDS),
    },
    {
      label: 'Memory',
      value: summary.memory === undefined ? null : `${percent(summary.memory)} %`,
      note: `${capacityText(summary.memoryBytes)} · ${formatBytes(allocated.memory)} assigned to running guests`,
      tone: toneOf(summary.memory, USAGE_THRESHOLDS),
    },
    {
      label: 'Storage',
      value: storageFraction === undefined ? null : `${percent(storageFraction)} %`,
      note: `${capacityText(storage)} · ${overview.storageEntries.filter((entry) => entry.available).length} available storages, shared ones counted once`,
      tone: toneOf(storageFraction, USAGE_THRESHOLDS),
    },
  ];
  if (ceph !== undefined) {
    items.push({
      label: `Ceph ${ceph.health.status}`,
      value: cephFraction === undefined ? null : `${percent(cephFraction)} %`,
      note: [ceph.capacity === undefined ? 'Capacity unknown' : capacityText(ceph.capacity), cephNote(ceph)].filter((part) => part !== '').join(' · '),
      tone: statusRole(ceph.health.status) === 'error' ? 'error' : statusRole(ceph.health.status) === 'attention' ? 'warning' : toneOf(cephFraction, CEPH_THRESHOLDS),
    });
  }
  return items;
}

/** The workload figures: nodes online, VMs and containers running, with what the rest are doing. */
export function workloadStats(overview: ClusterOverview): readonly StatItem[] {
  const { summary } = overview;
  const down = summary.nodes.total - summary.nodes.up;
  return [
    { label: 'Nodes online', value: `${summary.nodes.up}/${summary.nodes.total}`, note: down > 0 ? `${down} offline` : 'All online', tone: down > 0 ? 'error' : undefined },
    { label: 'VMs running', value: overview.virtualMachines.running, note: guestParts(overview.virtualMachines), tone: overview.virtualMachines.other > 0 ? 'warning' : undefined },
    { label: 'Containers running', value: overview.containers.running, note: guestParts(overview.containers), tone: overview.containers.other > 0 ? 'warning' : undefined },
  ];
}

function sectionsOf(overview: ClusterOverview): readonly DetailSection[] {
  const nodes = overview.nodes;
  const storage = overview.storageEntries;
  const guests = (id: string, title: string, loads: readonly GuestLoad[], fraction: (load: GuestLoad) => number | undefined, amount: (load: GuestLoad) => string): DetailSection => ({
    kind: 'table',
    id,
    title,
    placement: 'main',
    getRowKey: (load: GuestLoad) => load.entry.id,
    columns: [
      { id: 'guest', header: 'Guest', cell: (load: GuestLoad) => objectRef(load.entry.id, load.resourceKey, load.name) },
      { id: 'node', header: 'Node', width: 112, cell: (load: GuestLoad) => ({ kind: 'text', text: String(load.entry.node ?? '') }) },
      { id: 'usage', header: 'Usage', width: RATIO_COLUMN_WIDTH, cell: (load: GuestLoad) => ratioCell(fraction(load), title, USAGE_THRESHOLDS) },
      { id: 'amount', header: 'Amount', width: 150, align: 'end', cell: (load: GuestLoad) => ({ kind: 'text', text: amount(load) }) },
    ],
    rows: loads,
  });
  const sections: DetailSection[] = [
    {
      kind: 'table',
      id: 'nodes',
      title: 'Nodes',
      count: nodes.length,
      placement: 'main',
      getRowKey: (node: ClusterOverview['nodes'][number]) => node.entry.id,
      columns: [
        { id: 'node', header: 'Node', cell: (node: ClusterOverview['nodes'][number]) => objectRef(node.entry.id, RESOURCE_KEYS.node, node.name), keepEnd: () => 0 },
        { id: 'status', header: 'Status', width: 112, cell: (node: ClusterOverview['nodes'][number]) => statusCell(node.entry, 'status') },
        { id: 'cpu', header: 'CPU', width: RATIO_COLUMN_WIDTH, cell: (node: ClusterOverview['nodes'][number]) => ratioCell(node.cpu, `${node.name} CPU`, USAGE_THRESHOLDS) },
        { id: 'memory', header: 'Memory', width: RATIO_COLUMN_WIDTH, cell: (node: ClusterOverview['nodes'][number]) => ratioCell(node.online && node.memory.total > 0 ? node.memory.used / node.memory.total : undefined, `${node.name} memory`, USAGE_THRESHOLDS) },
        { id: 'guests', header: 'Guests', width: 80, align: 'end', cell: (node: ClusterOverview['nodes'][number]) => ({ kind: 'text', text: `${node.guests.running}/${node.guests.total}` }) },
        { id: 'uptime', header: 'Uptime', width: 96, align: 'end', cell: (node: ClusterOverview['nodes'][number]) => (node.online ? { kind: 'text', text: formatDuration(node.uptime) } : none()) },
      ],
      rows: nodes,
    },
    {
      kind: 'table',
      id: 'storage',
      title: 'Storage',
      count: storage.length,
      placement: 'main',
      getRowKey: (usage: ClusterOverview['storageEntries'][number]) => usage.entry.id,
      columns: [
        { id: 'storage', header: 'Storage', cell: (usage: ClusterOverview['storageEntries'][number]) => objectRef(usage.entry.id, RESOURCE_KEYS.storage, usage.label) },
        { id: 'type', header: 'Type', width: 96, cell: (usage: ClusterOverview['storageEntries'][number]) => ({ kind: 'text', text: `${usage.type}${usage.node === undefined ? ' · shared' : ''}` }) },
        { id: 'used', header: 'Used', width: RATIO_COLUMN_WIDTH, cell: (usage: ClusterOverview['storageEntries'][number]) => ratioCell(usage.available ? usage.fraction : undefined, `${usage.label} used`, USAGE_THRESHOLDS) },
        { id: 'size', header: 'Size', width: 150, align: 'end', cell: (usage: ClusterOverview['storageEntries'][number]) => (usage.available && usage.total > 0 ? { kind: 'text', text: capacityText(usage) } : none()) },
      ],
      rows: storage,
    },
    guests('top-cpu', 'Busiest guests by CPU', overview.topCpu, (load) => load.cpu, (load) => `${load.cores.toFixed(2)} of ${load.vcpus} vCPUs`),
    guests('top-memory', 'Largest guests by memory', overview.topMemory, (load) => (load.memory.total > 0 ? load.memory.used / load.memory.total : undefined), (load) => capacityText(load.memory)),
  ];
  return sections.filter((section) => section.kind !== 'table' || section.rows.length > 0);
}

/** The Overview of a connection: what needs attention, the capacity and workload figures, then its nodes, storage and busiest guests. */
export function overviewSections(overview: ClusterOverview, ceph: CephStatusSummary | undefined, stale: boolean): readonly DetailSection[] {
  const issues: Issue[] = [
    ...(stale ? [{ severity: 'warning' as const, message: 'The last refresh failed; figures may be stale' }] : []),
    ...overview.issues,
    ...(ceph?.health.checks ?? []).filter((check) => !check.muted).map((check): Issue => ({ severity: check.severity === 'HEALTH_ERR' ? 'danger' : 'warning', message: `Ceph: ${check.summary}` })),
  ];
  return [
    {
      kind: 'list',
      id: 'attention',
      title: issues.length === 0 ? 'Health' : 'Needs attention',
      ...(issues.length === 0 ? {} : { count: issues.length }),
      placement: 'main',
      rows: issues.length === 0 ? [{ id: 'well', lead: { kind: 'status', label: 'Healthy', role: 'healthy' }, title: { kind: 'text', text: ALL_WELL } }] : issueRows(issues),
    },
    { kind: 'stats', id: 'capacity', title: 'Capacity', placement: 'main', items: capacityStats(overview, ceph) },
    { kind: 'stats', id: 'workload', title: 'Workload', placement: 'main', items: workloadStats(overview) },
    ...sectionsOf(overview),
  ];
}

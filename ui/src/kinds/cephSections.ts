import type { StackBarPart } from '@omniviewdev/kit';
import type { DetailSection } from '@omniviewdev/runtime/ui/pages/v1';

import { formatBytes, formatDuration, statusRole } from '../utils/format';
import { type CephStatusSummary, type MonitorSummary, summarizeCephStatus } from '../utils/cephStatus';

import { none, ratioCell } from './cells';
import type { Entry } from '../data/entries';

// The detail view of `ceph status`: what `ceph -s` shows, laid out by concern. The Fields and JSON tabs keep the raw maps.

/** Health detail lines shown per check; OSD_DOWN and the like can list hundreds. */
export const MAX_DETAILS = 8;

const CEPH_THRESHOLDS = [
  { at: 0.75, tone: 'warning' },
  { at: 0.85, tone: 'error' },
] as const;

const grouped = new Intl.NumberFormat();

/** active+clean is healthy; PGs not serving I/O or with lost/damaged data are errors; anything else is in progress. */
export function pgStateRole(state: string): 'healthy' | 'error' | 'attention' {
  if (state === 'active+clean') return 'healthy';
  if (!state.includes('active') || /down|incomplete|stale|inconsistent/.test(state)) return 'error';
  return 'attention';
}

function monitorRole(mons: MonitorSummary): 'healthy' | 'error' | 'attention' {
  if (mons.inQuorum.length === 0) return 'error';
  return mons.inQuorum.length < mons.total ? 'attention' : 'healthy';
}

const status = (label: string, role: 'healthy' | 'error' | 'attention' | 'info') => ({ kind: 'status', label, role }) as const;

export function cephSections(summary: CephStatusSummary): readonly DetailSection[] {
  const sections: DetailSection[] = [];
  const { health, capacity, monitors, managers, osds, mds, services, pgs, io, progress } = summary;

  sections.push({
    kind: 'list',
    id: 'health',
    title: 'Health',
    count: health.checks.length,
    placement: 'main',
    rows:
      health.checks.length === 0
        ? [{ id: 'none', title: { kind: 'text', text: 'No health checks raised.' }, lead: { kind: 'status', label: health.status, role: statusRole(health.status) } }]
        : health.checks.map((check) => {
            const shown = check.details.slice(0, MAX_DETAILS);
            const more = check.details.length - shown.length;
            return {
              id: check.code,
              lead: { kind: 'status', label: check.muted ? 'Muted' : check.severity, role: check.muted ? 'stopped' : statusRole(check.severity) },
              title: { kind: 'text', text: check.summary },
              detail: [check.code, ...shown, ...(more > 0 ? [`and ${more} more`] : [])].join(' · '),
            } as const;
          }),
  });

  if (capacity) {
    const fraction = capacity.used / capacity.total;
    const parts: StackBarPart[] = [
      { value: capacity.used, label: 'Used', tone: fraction >= 0.85 ? 'error' : fraction >= 0.75 ? 'warning' : 'info', valueText: formatBytes(capacity.used) },
      { value: Math.max(capacity.total - capacity.used, 0), label: 'Free', tone: 'muted', valueText: formatBytes(Math.max(capacity.total - capacity.used, 0)) },
    ];
    sections.push(
      { kind: 'bar', id: 'capacity-bar', title: 'Capacity', label: `Raw capacity used ${(fraction * 100).toFixed(1)} %`, placement: 'main', parts, max: capacity.total },
      {
        kind: 'kv',
        id: 'capacity',
        title: 'Capacity details',
        placement: 'aside',
        rows: [
          { id: 'used', label: 'Used', cell: ratioCell(fraction, 'Raw capacity used', CEPH_THRESHOLDS) },
          { id: 'sizes', label: 'Size', cell: { kind: 'text', text: `${formatBytes(capacity.used)} of ${formatBytes(capacity.total)}` } },
          ...(capacity.available === undefined ? [] : [{ id: 'available', label: 'Available', cell: { kind: 'quantity', value: capacity.available, unit: 'bytes' } as const }]),
          ...(capacity.stored === undefined ? [] : [{ id: 'stored', label: 'Stored data', cell: { kind: 'text', text: `${formatBytes(capacity.stored)} before replication` } as const }]),
          ...(capacity.objects === undefined ? [] : [{ id: 'objects', label: 'Objects', cell: { kind: 'text', text: grouped.format(capacity.objects) } as const }]),
        ],
      },
    );
  }

  const serviceRows = [
    ...(monitors
      ? [
          {
            id: 'monitors',
            label: 'Monitors',
            cell: status(
              `${monitors.inQuorum.length} of ${monitors.total} in quorum${monitors.inQuorum.length > 0 ? ` (${monitors.inQuorum.join(', ')})` : ''}${monitors.outOfQuorum.length > 0 ? `, out: ${monitors.outOfQuorum.join(', ')}` : ''}${monitors.quorumAgeSeconds === undefined ? '' : ` · formed ${formatDuration(monitors.quorumAgeSeconds)} ago`}`,
              monitorRole(monitors),
            ),
            wide: true,
          },
        ]
      : []),
    ...(managers
      ? [
          {
            id: 'managers',
            label: 'Managers',
            cell: status(
              `${managers.active ? `${managers.active} active` : 'no active manager'}${managers.standbyCount > 0 ? `, ${managers.standbyCount} standby${managers.standbys.length > 0 ? ` (${managers.standbys.join(', ')})` : ''}` : ''}`,
              managers.active && managers.available !== false ? 'healthy' : 'error',
            ),
            wide: true,
          },
        ]
      : []),
    ...(osds ? [{ id: 'osds', label: 'OSDs', cell: status(`${osds.up} up, ${osds.in} in, of ${osds.total}`, osds.up < osds.total || osds.in < osds.total ? 'attention' : 'healthy'), wide: true }] : []),
    ...(mds
      ? [
          {
            id: 'mds',
            label: 'Metadata servers',
            cell: status(
              `${mds.ranks.map((rank) => (rank.state === 'up:active' ? rank.name : `${rank.name} (${rank.state})`)).join(', ') || 'none'}${mds.ranks.length > 0 ? ' active' : ''}${mds.standbyCount > 0 ? `, ${mds.standbyCount} standby` : ''}`,
              mds.ranks.every((rank) => rank.state === 'up:active') ? 'healthy' : 'attention',
            ),
            wide: true,
          },
        ]
      : []),
    ...services.map((service) => ({ id: service.name, label: service.name, cell: { kind: 'text', text: `${service.count} ${service.count === 1 ? 'daemon' : 'daemons'}` } as const, wide: true })),
  ];
  if (serviceRows.length > 0) sections.push({ kind: 'kv', id: 'services', title: 'Services', placement: 'main', rows: serviceRows });

  if (pgs) {
    sections.push({
      kind: 'table',
      id: 'pgs',
      title: 'Placement groups',
      count: pgs.total,
      placement: 'main',
      getRowKey: (row: { state: string; count: number }) => row.state,
      columns: [
        { id: 'state', header: 'State', cell: (row: { state: string; count: number }) => status(row.state, pgStateRole(row.state)) },
        { id: 'count', header: 'PGs', width: 100, align: 'end', cell: (row: { state: string; count: number }) => ({ kind: 'number', value: row.count }) },
      ],
      rows: pgs.byState,
    });
    if (pgs.degraded !== undefined || pgs.misplaced !== undefined) {
      sections.push({
        kind: 'kv',
        id: 'pg-objects',
        title: 'Objects',
        placement: 'aside',
        rows: [
          ...(pgs.degraded === undefined ? [] : [{ id: 'degraded', label: 'Degraded', cell: { kind: 'text', text: `${(pgs.degraded * 100).toFixed(1)} %` } as const }]),
          ...(pgs.misplaced === undefined ? [] : [{ id: 'misplaced', label: 'Misplaced', cell: { kind: 'text', text: `${(pgs.misplaced * 100).toFixed(1)} %` } as const }]),
        ],
      });
    }
  }

  if (io) {
    sections.push({
      kind: 'kv',
      id: 'io',
      title: 'Client I/O',
      placement: 'aside',
      rows: [
        { id: 'read', label: 'Read', cell: { kind: 'text', text: `${formatBytes(io.readBytes)}/s · ${grouped.format(io.readOps)} op/s` } },
        { id: 'write', label: 'Write', cell: { kind: 'text', text: `${formatBytes(io.writeBytes)}/s · ${grouped.format(io.writeOps)} op/s` } },
        ...(io.recoveryBytes === undefined && io.recoveryObjects === undefined ? [] : [{ id: 'recovery', label: 'Recovery', cell: { kind: 'text', text: `${formatBytes(io.recoveryBytes ?? 0)}/s · ${grouped.format(io.recoveryObjects ?? 0)} objects/s` } as const }]),
      ],
    });
  }

  if (progress.length > 0) {
    sections.push({
      kind: 'list',
      id: 'progress',
      title: 'In progress',
      count: progress.length,
      placement: 'main',
      rows: progress.map((event) => ({ id: event.message, title: { kind: 'text', text: event.message }, meta: ratioCell(event.fraction, event.message) })),
    });
  }

  sections.push({
    kind: 'kv',
    id: 'cluster',
    title: 'Cluster',
    placement: 'aside',
    rows: [{ id: 'fsid', label: 'FSID', cell: summary.fsid === '' ? none() : { kind: 'text', text: summary.fsid, mono: true } }, ...(summary.release === undefined ? [] : [{ id: 'release', label: 'Release', cell: { kind: 'text', text: summary.release } as const }])],
  });
  return sections;
}

/** The sections of the Overview tab of a Ceph cluster's page. */
export const cephOverview = (entry: Entry): readonly DetailSection[] => cephSections(summarizeCephStatus(entry.data));

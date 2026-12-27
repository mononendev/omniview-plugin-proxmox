import type { Cell } from '@omniviewdev/kit';
import type { DetailKvSection, DetailListSection, DetailSection, DetailTableSection } from '@omniviewdev/runtime/ui/pages/v1';

import type { Entry } from '../data/entries';
import { formatBytes, formatPercent, numberOf } from '../utils/format';
import { changesOf, pendingText, type PendingEntry } from '../guest/pending';

import { none, RATIO_COLUMN_WIDTH, ratioCell, statusCell, USAGE_THRESHOLDS } from './cells';
import type { KindDefinition } from './definition';
import { kindOf } from './index';

// The sections of the Overview tab of an object's page, typed data the host lays out: the kind's own columns first (formatted as its table formats them), then what the type adds. The raw fields of the
// native object are the Fields tab's, and its JSON the JSON tab's.

/** The identity facts of an object: its table's columns as name and value pairs. */
export function summarySection(kind: KindDefinition, entry: Entry): DetailKvSection {
  return {
    kind: 'kv',
    id: 'summary',
    title: 'Summary',
    columns: 2,
    rows: kind.columns.map((column) => ({ id: column.id, label: column.header, cell: column.cell(entry) })),
  };
}

/** A link to an object's page. */
export function objectRef(id: string, type: string, text: string): Cell {
  const target = kindOf(type);
  return target === undefined ? { kind: 'text', text } : { kind: 'ref', text, to: { page: target.detailPage, params: { id } } };
}

type GuestRow = { readonly entry: Entry; readonly name: string; readonly running: boolean };

/** The guests placed on a node, running first, with their live CPU and memory use. */
export function guestsSection(node: string, guests: readonly Entry[], nameOf: (entry: Entry) => string): DetailTableSection<GuestRow> | undefined {
  const rows: GuestRow[] = guests
    .filter((entry) => entry.data.node === node)
    .map((entry) => ({ entry, name: nameOf(entry), running: entry.data.status === 'running' }))
    .sort((a, b) => Number(b.running) - Number(a.running) || a.name.localeCompare(b.name, undefined, { numeric: true }));
  if (rows.length === 0) return undefined;
  const running = rows.filter((row) => row.running).length;
  return {
    kind: 'table',
    id: 'guests',
    title: 'Guests',
    count: rows.length,
    placement: 'main',
    getRowKey: (row) => row.entry.id,
    columns: [
      { id: 'guest', header: 'Guest', cell: (row) => objectRef(row.entry.id, row.entry.type, row.name) },
      { id: 'status', header: 'Status', width: 112, cell: (row) => statusCell(row.entry.data, 'status') },
      { id: 'cpu', header: 'CPU', width: RATIO_COLUMN_WIDTH, cell: (row) => (row.running ? ratioCell(numberOf(row.entry.data.cpu), 'CPU', USAGE_THRESHOLDS) : none()) },
      {
        id: 'memory',
        header: 'Memory',
        // The bar, and an amount as long as `104.4 GiB / 128.0 GiB` beside it.
        width: 232,
        cell: ({ entry, running: up }) => {
          const used = numberOf(entry.data.mem);
          const total = numberOf(entry.data.maxmem);
          if (!up || used === undefined || !total) return none();
          return { kind: 'ratio', value: used / total, label: 'Memory', text: `${formatBytes(used)} / ${formatBytes(total)}`, thresholds: USAGE_THRESHOLDS };
        },
      },
    ],
    rows,
    // The summary line: running of all.
    ...(running === rows.length ? {} : {}),
  };
}

export type PendingRead = { readonly state: 'loading' } | { readonly state: 'failed'; readonly message: string } | { readonly state: 'ready'; readonly entries: readonly PendingEntry[] };

/** The VM's staged configuration: the keys that differ between what it runs and what the next start applies. */
export function pendingSections(read: PendingRead, refresh: () => void): readonly DetailSection[] {
  const action = { label: 'Refresh', icon: 'refresh', onSelect: refresh } as const;
  const note = (id: string, text: string, role?: 'error'): DetailListSection => ({
    kind: 'list',
    id,
    title: 'Pending changes',
    placement: 'main',
    action,
    rows: [{ id, title: { kind: 'text', text }, ...(role === undefined ? {} : { lead: { kind: 'status', label: 'Error', role } }) }],
  });
  if (read.state === 'loading') return [note('pending', 'Reading the pending configuration…')];
  if (read.state === 'failed') return [note('pending', `Could not read the pending configuration: ${read.message}`, 'error')];
  const changes = changesOf(read.entries);
  if (changes.length === 0) return [note('pending', 'No pending configuration changes.')];
  return [
    {
      kind: 'table',
      id: 'pending',
      title: 'Pending changes',
      count: changes.length,
      placement: 'main',
      action,
      getRowKey: (row: PendingEntry) => row.key,
      columns: [
        { id: 'key', header: 'Setting', cell: (row: PendingEntry) => ({ kind: 'text', text: row.key, mono: true }) },
        { id: 'value', header: 'Current value', cell: (row: PendingEntry) => (row.value === undefined ? none('Not set') : { kind: 'text', text: row.value, mono: true }) },
        { id: 'pending', header: 'Pending value', cell: (row: PendingEntry) => ({ kind: 'text', text: pendingText(row), mono: true }) },
      ],
      rows: changes,
    },
    {
      kind: 'list',
      id: 'pending-note',
      title: 'Restart needed',
      placement: 'aside',
      rows: [{ id: 'restart', title: { kind: 'text', text: 'Pending changes require a restart of the VM.' }, detail: 'Shut down and start the VM to apply them.', lead: { kind: 'status', label: 'Attention', role: 'attention' } }],
    },
  ];
}

/** A figure with the words of a usage: `45.2 %` and what it is of. */
export const usageText = (fraction: number | undefined): string => (fraction === undefined ? '–' : formatPercent(fraction));

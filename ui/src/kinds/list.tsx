import { CellView, ConfirmDialog, type Cell, type DataTableColumn } from '@omniviewdev/kit';
import type { ContextV1, FrameV1, ListPageDefinition, ListPageV1, ListPageViewV1, ListSource } from '@omniviewdev/runtime/ui/pages/v1';
import { typeVisualKey, type VisualKey } from '@omniviewdev/runtime/ui/v2';
import { useEffect, useLayoutEffect, useMemo, useState } from 'react';

import { CLUSTER_GONE_TEXT, connectionFace, NO_CONNECTIONS_TEXT, useChosenConnection } from '../connection/chosen';
import { PROVIDER } from '../constants';
import type { Entry } from '../data/entries';
import { newest as newestOf } from '../data/newest';
import { useKindRows } from '../data/useKindRows';
import { logsMenuItem } from '../logs';
import { PLUGIN_NAME } from '../plugin';
import { NO_SSH_SETTINGS, shellMenuItems, shellSettingsOf } from '../shell';
import { formatPercent } from '../utils/format';

import type { KindColumn, KindDefinition } from './definition';
import { listDeletes } from './delete';
import { holdWindow, windowOf } from './host';

// The ONE list page of the plugin: any type, drawn from its definition. The host's list page draws the definition (the columns, the words) and the source the page's hook answers; nothing
// here knows which type it is given. A row opens its object's page, and its actions (start, stop, migrate, delete…) are the host's, made from the backend's descriptors for the type: the page names none.

const refreshNothing = (): Promise<void> => Promise.resolve();
const WAITING: ListSource<never> = { state: { kind: 'loading' }, rows: [], complete: false, refreshing: false, refresh: refreshNothing };
const NO_CONNECTIONS: ListSource<never> = { ...WAITING, state: { kind: 'failed', message: NO_CONNECTIONS_TEXT } };
const CLUSTER_GONE: ListSource<never> = { ...WAITING, state: { kind: 'failed', message: CLUSTER_GONE_TEXT } };

/** The glyph and the name cell take the first 28 px of the identity column. */
const NAME_LEAD = 28;

/** The identity cell of a row: the object's name, which opens its page. An object without a name says its ID. */
function identityCell(kind: KindDefinition, spec: KindColumn, entry: Entry): Cell {
  return { kind: 'ref', text: cellText(spec.cell(entry)) || entry.id, to: { page: kind.detailPage, params: { id: entry.id } } };
}

function tableColumn(kind: KindDefinition, spec: KindColumn): DataTableColumn<Entry> {
  const column = {
    id: spec.id,
    header: spec.header,
    fit: spec.fit,
    ...(spec.width === undefined ? {} : { width: spec.width }),
    ...(spec.align === undefined ? {} : { align: spec.align }),
    cell: (entry: Entry) => <CellView cell={spec.fit === 'id' ? identityCell(kind, spec, entry) : spec.cell(entry)} />,
  } satisfies DataTableColumn<Entry>;
  const sortKey = spec.sort === undefined ? {} : { sortKey: (entry: Entry) => spec.sortValue?.(entry), sortKind: spec.sort };
  return spec.fit === 'id' ? { ...column, ...sortKey, lead: NAME_LEAD } : { ...column, ...sortKey };
}

/** The table's columns of a type. */
export const tableColumns = (kind: KindDefinition): ReadonlyArray<DataTableColumn<Entry>> => kind.columns.map((spec) => tableColumn(kind, spec));

/** The visual key of a type: what the tile, the sidebar and the tab draw it as. */
export const typeKeyOf = (kind: Pick<KindDefinition, 'type'>): VisualKey => typeVisualKey(PROVIDER, kind.type);

export function listDefinition(kind: KindDefinition): ListPageDefinition<Entry> {
  return {
    title: kind.nouns.other,
    nouns: kind.nouns,
    tile: { icon: kind.tile.icon, tone: kind.tile.tone, type: typeKeyOf(kind) },
    columns: tableColumns(kind),
    defaultSort: kind.defaultSort,
    lines: 1,
    getRowKey: (entry) => entry.key,
    searchText: (entry) => [kind.name(entry), entry.id, ...kind.columns.map((column) => cellText(column.cell(entry)))].join(' ').toLowerCase(),
    rowDetail: (entry) => ({ page: kind.detailPage, params: { id: entry.id } }),
    rowLabel: kind.name,
    rowMenu: (entry) => {
      const held = windowOf(entry.record.route.connection, kind.type);
      const logs = logsMenuItem(held?.panel, entry, held?.scope ?? '');
      const shellOptions = held === undefined ? {} : { latest: () => held.latest(entry.id), onFailed: () => held.shellFailed(entry) };
      return [...shellMenuItems(held?.panel?.terminal, entry, held?.shell ?? NO_SSH_SETTINGS, shellOptions), ...(logs === undefined ? [] : [logs])];
    },
  };
}

function cellText(cell: ReturnType<KindColumn['cell']>): string {
  switch (cell.kind) {
    case 'text':
    case 'ref':
      return cell.text;
    case 'status':
      return cell.label;
    case 'ratio':
      return cell.text ?? formatPercent(cell.value);
    case 'number':
    case 'quantity':
      return String(cell.value);
    case 'tags':
      return cell.items.map((item) => item.text).join(' ');
    default:
      return '';
  }
}

/** How the page sits in the frame: the tab, the status bar's path and the scope lane, declared from the first render. */
export function kindFrame(kind: KindDefinition, connection: Parameters<typeof connectionFace>[0]): FrameV1 {
  const title = kind.nouns.other;
  return { tab: { title, icon: kind.tile.icon }, path: [PLUGIN_NAME, ...(connection.named === undefined ? [] : [connection.named]), title], scope: [connectionFace(connection)] };
}

/** A type's list page's one data hook: which connection it reads, the objects of the type and the state they are in, and how the page sits in the frame. */
export function useKindPage(kind: KindDefinition, { plugin, route, panel }: ContextV1): ListPageViewV1<Entry> {
  const connection = useChosenConnection(plugin, route.connection);
  const { chosen, pending } = connection;
  const rows = useKindRows(kind.type, chosen?.id);
  const scope = connection.named ?? '';
  const connectionID = chosen?.id;
  const shell = useMemo(() => shellSettingsOf(chosen), [chosen]);
  // The rows shown now, for a shell whose record is replaced while it starts.
  const [newest] = useState(() => newestOf<readonly Entry[]>([]));
  useEffect(() => newest.set(rows.entries), [newest, rows.entries]);
  // The shell of a row that could not be opened, which the list says.
  const [failedShell, setFailedShell] = useState<Entry | undefined>(undefined);
  // The row's menu is built when it opens, from what the page was given.
  useLayoutEffect(
    () =>
      connectionID === undefined
        ? undefined
        : holdWindow(connectionID, kind.type, { panel, scope, shell, latest: (id) => newest.get().find((entry) => entry.id === id), shellFailed: setFailedShell }),
    [connectionID, kind.type, panel, scope, shell, newest],
  );
  const source = useMemo<ListSource<Entry>>(
    () => ({ state: rows.state, rows: rows.entries, complete: rows.complete, refreshing: rows.refreshing, refresh: rows.refresh }),
    [rows.state, rows.entries, rows.complete, rows.refreshing, rows.refresh],
  );
  const frame = kindFrame(kind, connection);
  if (chosen === undefined) return { frame, source: pending ? WAITING : route.connection === undefined ? NO_CONNECTIONS : CLUSTER_GONE };
  const remove = listDeletes(kind);
  const layer =
    failedShell === undefined ? undefined : (
      <ConfirmDialog
        title="Couldn't open a shell"
        icon="square-terminal"
        subject={{ name: kind.name(failedShell), kind: kind.nouns.one, meta: failedShell.id }}
        message="The host could not open a shell for this object. Open it again, or from the object's page; the terminal tab, if one opened, says why."
        confirmLabel="Close"
        phase="result"
        onConfirm={() => setFailedShell(undefined)}
        onCancel={() => setFailedShell(undefined)}
      />
    );
  return {
    frame,
    source,
    ...(layer === undefined ? {} : { layer }),
    record: recordOf,
    typeTarget: rows.typeTarget,
    ...(remove === undefined ? {} : { delete: remove }),
  };
}

const recordOf = (entry: Entry) => entry.record;

/** The list page of a type as the plugin contributes it (`contributionV1.pages`). */
export function listPage(kind: KindDefinition): ListPageV1<Entry> & { readonly resourceType: VisualKey } {
  return { kind: 'list', resourceType: typeKeyOf(kind), definition: listDefinition(kind), usePage: (context) => useKindPage(kind, context) };
}

import type { MenuItem } from '@omniviewdev/kit';
import type { LogOpenOptionsV1, LogTargetV1, PanelHostV1, RouteV1 } from '@omniviewdev/runtime/ui/pages/v1';
import { exactBody, openLogSession, type HostRecord, type LogSession } from '@omniviewdev/runtime/ui/v2';

import { PLUGIN_ID, PROVIDER, RESOURCE_KEYS } from './constants';
import type { Entry } from './data/entries';
import { kindOf } from './kinds';

// "View logs" of a node, the Ceph daemons and a task. A session is opened on ONE resource, which the backend resolves into its sources (log contract v2): a node, an OSD, a monitor, a manager or a
// metadata server into its journal (one source for each unit, `journal`; the host's own controls choose the unit), a task into its log (`task`). The plugin chooses no source: the first opening has none selected, which
// is the default one, and the host's strip and picker change it from there.

/** The types that have logs. */
export const LOG_TYPES: ReadonlySet<string> = new Set([
  RESOURCE_KEYS.node,
  RESOURCE_KEYS.cephOSD,
  RESOURCE_KEYS.cephMonitor,
  RESOURCE_KEYS.cephManager,
  RESOURCE_KEYS.cephMetadataServer,
  RESOURCE_KEYS.task,
]);

export const NO_LOGS_PANEL = 'This version of Omniview cannot open logs.';

/** The lines wanted for the whole view of a journal at its first opening. A task's log has no timestamps and is read whole. */
const TAIL_BUDGET = 1000;
const NO_TAIL = 0;

/** What names a session: the connection and the object, encoded because an id may hold slashes and colons (a task's UPID). */
export function logTargetId(connection: string, type: string, id: string): string {
  return ['log', connection, type, id].map(encodeURIComponent).join('/');
}

/** Opens the session of one resource and hands the runtime's store over as it is: it is a kit `LogFeed` and the contract's `LogFeedV1`. A Since reads the whole range with no tail. */
export function openLogs(record: HostRecord, type: string, id: string, options?: LogOpenOptionsV1): LogSession {
  return openLogSession({
    plugin: PLUGIN_ID,
    connection: record.route.connection,
    origins: [{ resourceKey: type, resourceId: id, resourceData: exactBody(record.record), reference: record.record.reference, route: record.route }],
    follow: true,
    tailBudget: options?.since === undefined ? TAIL_BUDGET : NO_TAIL,
    selection: options?.selection,
    limit: options?.limit,
    sinceTime: options?.since,
    previous: options?.previous,
  });
}

/** The descriptor of the logs of one object: plain data and one function; opening it starts nothing. */
export function logTarget(entry: Entry, scope: string): LogTargetV1 {
  const kind = kindOf(entry.type);
  const name = kind?.name(entry) ?? entry.id;
  const route: RouteV1 = { page: kind?.detailPage ?? '', connection: entry.record.route.connection, params: { id: entry.id } };
  return {
    id: logTargetId(entry.record.route.connection, entry.type, entry.id),
    title: name,
    scope,
    resource: {
      label: `${kind?.kind ?? 'Resource'} ${name}`,
      ...(kind === undefined ? {} : { kind: kind.kind, icon: kind.tile.icon }),
      addressKey: entry.record.addressKey,
      type: { provider: PROVIDER, type: entry.type },
      route,
    },
    open: (options) => openLogs(entry.record, entry.type, entry.id, options),
  };
}

export type LogsCommand = { readonly disabledReason?: string; readonly open: () => void };

/** The Logs command of one object: what pressing it does, and when it cannot be pressed, why. */
export function logsCommand(panel: PanelHostV1 | undefined, entry: Entry | undefined, scope: string): LogsCommand {
  if (panel === undefined) return { disabledReason: NO_LOGS_PANEL, open: () => undefined };
  if (entry === undefined || !LOG_TYPES.has(entry.type)) return { disabledReason: 'This type has no logs.', open: () => undefined };
  return {
    open: () => {
      panel.logs.open(logTarget(entry, scope));
    },
  };
}

/** The Logs item of a row's menu, or none for a type that has no logs. */
export function logsMenuItem(panel: PanelHostV1 | undefined, entry: Entry, scope: string): MenuItem | undefined {
  if (!LOG_TYPES.has(entry.type)) return undefined;
  const { disabledReason, open } = logsCommand(panel, entry, scope);
  return { kind: 'action', id: 'logs', label: 'View logs', icon: 'scroll-text', ...(disabledReason === undefined ? {} : { disabled: disabledReason }), onSelect: open };
}

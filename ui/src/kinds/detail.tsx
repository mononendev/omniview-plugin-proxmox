import type { PageHeaderCommand, PageHeaderMenuItem } from '@omniviewdev/kit';
import type { ContextV1, DetailPageV1, DetailTab, DetailPageViewV1, DetailSection, DetailSource, DetailView } from '@omniviewdev/runtime/ui/pages/v1';
import { callAction, extensionRootOf, jsonToValue, parseAppError, resourceVisualKey, useBinding, type PluginGraphBinding } from '@omniviewdev/runtime/ui/v2';
import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react';

import { connectionFace, useChosenConnection } from '../connection/chosen';
import { PLUGIN_ID, RESOURCE_KEYS } from '../constants';
import type { Entry } from '../data/entries';
import { useKindRows } from '../data/useKindRows';
import { useObject } from '../data/useObject';
import { ConfigSheet } from '../guest/configSheet';
import { entriesOfAnswer, onConfigChanged } from '../guest/pending';
import { logsCommand, LOG_TYPES } from '../logs';
import { HostTab, HOST_TYPES } from '../host/HostTab';
import { LiveTab, LIVE_TYPES } from '../live/LiveTab';
import { MetricsTab } from '../metrics/MetricsTab';
import { METRIC_TYPES } from '../metrics/sections';
import { modesOf, NO_SSH, shellCommand, shellModeItems, shellSettingsOf, SHELL_TYPES } from '../shell';
import { HostKeySheet } from '../ssh/hostKeySheet';

import { cephOverview } from './cephSections';
import { deleteCommandOf } from './delete';
import type { KindDefinition } from './definition';
import { guestName } from './guest';
import { typeKeyOf } from './list';
import { relatedSections } from './related';
import { guestsSection, pendingSections, summarySection, type PendingRead } from './sections';
import { FieldsTab, JsonTab } from './tabs';

// The ONE detail page of the plugin: the page of one object of any type, drawn from its definition. The host draws the header, the tab strip and the Overview's typed sections; what differs between types
// is which tabs the object has and what its Overview adds to the summary of its table's columns. The page's actions (start, stop, migrate, clone, snapshots…) are the host's, made from the record the
// page hands over; the page's own commands are the ones the host cannot know: a shell, the logs, the edit of a guest's configuration.

/** The types whose relationships the backend declares. */
const GRAPH_TYPES: ReadonlySet<string> = new Set([RESOURCE_KEYS.node, RESOURCE_KEYS.storage, RESOURCE_KEYS.virtualMachine, RESOURCE_KEYS.container, RESOURCE_KEYS.task, RESOURCE_KEYS.snapshot]);
const GUEST_TYPES: ReadonlySet<string> = new Set([RESOURCE_KEYS.virtualMachine, RESOURCE_KEYS.container]);

/** The tabs of a type's page, in order. */
export function tabsOf(type: string): readonly DetailTab[] {
  return [
    { id: 'overview', label: 'Overview' },
    { id: 'fields', label: 'Fields', icon: 'braces' },
    ...(GRAPH_TYPES.has(type) ? [{ id: 'related', label: 'Related', icon: 'waypoints' } as const] : []),
    ...(METRIC_TYPES.has(type) ? [{ id: 'metrics', label: 'Metrics', icon: 'activity' } as const] : []),
    ...(LIVE_TYPES.has(type) ? [{ id: 'live', label: 'Live', icon: 'gauge' } as const] : []),
    ...(HOST_TYPES.has(type) ? [{ id: 'host', label: type === RESOURCE_KEYS.node ? 'Host' : 'Host view', icon: 'server' } as const] : []),
    { id: 'json', label: 'JSON', icon: 'file-json' },
  ];
}

const NO_SECTIONS: readonly DetailSection[] = [];
const NOTHING = (): Promise<void> => Promise.resolve();

/** The staged configuration of a VM, read through the `pending` action: again after a configuration write, and when the section is refreshed. */
function usePending(entry: Entry | undefined): { readonly read: PendingRead; readonly refresh: () => void } {
  const [read, setRead] = useState<PendingRead>({ state: 'loading' });
  const [revision, setRevision] = useState(0);
  // The request is of the object the page names, not of each delivery of its record: the latest record is read when the read is made.
  const latest = useRef(entry);
  useEffect(() => {
    latest.current = entry;
  });
  const connection = entry?.record.route.connection;
  const id = entry?.id;
  const reading = entry !== undefined;
  useEffect(() => {
    const target = latest.current;
    if (!reading || target === undefined) return undefined;
    const abort = new AbortController();
    setRead({ state: 'loading' });
    callAction({ pluginID: PLUGIN_ID, request: { route: target.record.route, action: 'pending', input: jsonToValue({}), reference: target.record.record.reference }, signal: abort.signal })
      .then((answer) => {
        if (!abort.signal.aborted) setRead({ state: 'ready', entries: entriesOfAnswer(answer) });
      })
      .catch((error: unknown) => {
        if (!abort.signal.aborted) setRead({ state: 'failed', message: error instanceof Error && !('code' in error) ? error.message : parseAppError(error).detail });
      });
    return () => abort.abort();
  }, [reading, connection, id, revision]);
  useEffect(
    () =>
      onConfigChanged((changed) => {
        if (changed.connection === connection && changed.id === id) setRevision((n) => n + 1);
      }),
    [connection, id],
  );
  return { read, refresh: () => setRevision((n) => n + 1) };
}

type NeighbourhoodBinding = Extract<PluginGraphBinding, { readonly read: 'neighbourhood' }>;

/** The resources one relationship away from the object, from the host's graph. */
function useRelated(entry: Entry | undefined, enabled: boolean) {
  const reference = entry?.record.record.reference;
  const connection = entry?.record.route.connection;
  const binding = useMemo<NeighbourhoodBinding | undefined>(
    () => (!enabled || reference === undefined || connection === undefined ? undefined : { source: 'graph', read: 'neighbourhood', request: { target: { pluginID: PLUGIN_ID, route: { connection }, reference }, up: 1, down: 1 } }),
    [enabled, reference, connection],
  );
  const graph = useBinding(binding);
  return useMemo(() => (graph.data === undefined ? undefined : relatedSections(graph.data)), [graph.data]);
}

/** Holds the entry that a page shows now, for a callback that outlives the render it was made in. */
function newestEntry() {
  let entry: Entry | undefined;
  return {
    get: () => entry,
    set: (next: Entry | undefined) => {
      entry = next;
    },
  };
}

/** A type's page's one data hook: which connection it reads, the object and the state it is in, what the page adds to the summary, and the commands of the header. */
export function useKindDetailPage(kind: KindDefinition, context: ContextV1): DetailPageViewV1 {
  const { plugin, route, panel, deleteResources } = context;
  const id = route.params.id ?? '';
  const connection = useChosenConnection(plugin, route.connection, 'none');
  const connectionID = connection.chosen?.id;
  const view = useObject(kind.type, connectionID, id);
  const { entry } = view;
  const isNode = kind.type === RESOURCE_KEYS.node;
  const isVm = kind.type === RESOURCE_KEYS.virtualMachine;
  const vms = useKindRows(RESOURCE_KEYS.virtualMachine, isNode ? connectionID : undefined, { startOnce: false });
  const containers = useKindRows(RESOURCE_KEYS.container, isNode ? connectionID : undefined, { startOnce: false });
  const pending = usePending(isVm ? entry : undefined);
  const related = useRelated(entry, GRAPH_TYPES.has(kind.type));
  const [editing, setEditing] = useState(false);
  const [failed, setFailed] = useState(false);
  const [hostKey, setHostKey] = useState(false);
  const shellSettings = useMemo(() => shellSettingsOf(connection.chosen), [connection.chosen]);
  // The newest entry, for a Shell press whose record is replaced while the shell starts.
  const [newest] = useState(newestEntry);
  useEffect(() => newest.set(entry), [newest, entry]);

  const overview = useMemo<readonly DetailSection[]>(() => {
    if (entry === undefined) return NO_SECTIONS;
    if (kind.type === RESOURCE_KEYS.cephCluster) return cephOverview(entry);
    const sections: DetailSection[] = [summarySection(kind, entry)];
    if (isNode) {
      const guests = guestsSection(String(entry.data.node ?? ''), [...vms.entries, ...containers.entries], guestName);
      if (guests !== undefined) sections.push(guests);
    }
    if (isVm) sections.push(...pendingSections(pending.read, pending.refresh));
    return sections;
  }, [kind, entry, isNode, isVm, vms.entries, containers.entries, pending.read, pending.refresh]);

  const status: DetailPageViewV1['source']['state'] = connection.chosen === undefined && !connection.pending ? { kind: 'not-found', message: 'The connection no longer exists.' } : view.state;
  const scope = connection.named ?? '';
  let detail: DetailView | undefined;
  if (entry !== undefined && (status.kind === 'ready' || status.kind === 'failed')) {
    const name = kind.name(entry);
    const state = kind.state?.(entry);
    const shellOptions = { onFailed: () => setFailed(true), latest: newest.get };
    const shell = SHELL_TYPES.has(entry.type) ? shellCommand(panel?.terminal, entry, shellSettings, shellOptions) : undefined;
    const logs = LOG_TYPES.has(entry.type) ? logsCommand(panel, entry, scope) : undefined;
    const commands: PageHeaderCommand[] = [
      ...(GUEST_TYPES.has(entry.type) ? [{ id: 'edit-config', label: 'Edit configuration', icon: 'settings-2', onSelect: () => setEditing(true) } as const] : []),
      ...(shell === undefined ? [] : [{ id: 'shell', label: 'Shell', icon: 'square-terminal', onSelect: shell.open, ...(shell.disabledReason === undefined ? {} : { disabledReason: shell.disabledReason }) } as const]),
      ...(logs === undefined ? [] : [{ id: 'logs', label: 'Logs', icon: 'scroll-text', onSelect: logs.open, ...(logs.disabledReason === undefined ? {} : { disabledReason: logs.disabledReason }) } as const]),
    ];
    // The Shell button opens the cluster's default mode; the menu offers every mode, each with the reason it cannot be used, and the node's SSH host key.
    const menu: PageHeaderMenuItem[] = [
      ...(modesOf(entry.type).length > 1 ? [{ id: 'shell-modes', label: 'Open shell with', icon: 'square-terminal', items: shellModeItems(panel?.terminal, entry, shellSettings, shellOptions) } as const] : []),
      ...(isNode
        ? [{ id: 'ssh-host-key', label: 'SSH host key…', icon: 'key-round', onSelect: () => setHostKey(true), ...(shellSettings.ssh ? {} : { disabled: NO_SSH }) } as const]
        : []),
    ];
    const remove = deleteCommandOf(kind, entry);
    const danger: PageHeaderCommand | undefined =
      remove === undefined || deleteResources === undefined
        ? undefined
        : {
            id: 'delete',
            label: 'Delete',
            ...(remove.disabledReason === undefined ? {} : { disabledReason: remove.disabledReason }),
            onSelect: () => {
              if (remove.target !== undefined) deleteResources([remove.target]);
            },
          };
    detail = {
      visual: resourceVisualKey(entry.record.addressKey),
      ...(extensionRootOf(entry.record) === undefined ? {} : { extensionRoot: extensionRootOf(entry.record) }),
      ...(state === undefined ? {} : { state }),
      facts: [
        { text: entry.id, mono: true, copy: { label: `Copy ${name}`, onCopy: () => void navigator.clipboard?.writeText(entry.id) } },
        ...(typeof entry.data.node === 'string' && !isNode ? [{ text: entry.data.node, icon: 'server' } as const] : []),
      ],
      commands: {
        ...(commands[0] === undefined ? {} : { primary: commands[0] }),
        ...(commands.length > 1 ? { secondary: commands.slice(1, 3) } : {}),
        ...(danger === undefined ? {} : { danger }),
        ...(menu.length > 0 ? { menu } : {}),
      },
      ...(failed ? { operation: { title: 'Open shell', state: 'failed', text: 'The host could not open a shell for this object.', onDismiss: () => setFailed(false) } as const } : {}),
      ...(editing ? { layer: <ConfigSheet key={entry.id} entry={entry} onClose={() => setEditing(false)} /> as ReactNode } : {}),
      ...(hostKey && isNode ? { layer: <HostKeySheet key={entry.id} entry={entry} onClose={() => setHostKey(false)} /> as ReactNode } : {}),
      tabs: {
        overview: { kind: 'overview', sections: overview },
        fields: { kind: 'custom', content: <FieldsTab entry={entry} />, fill: true },
        ...(related === undefined ? { related: { kind: 'overview', sections: NO_SECTIONS } as const } : { related: { kind: 'overview', sections: related } as const }),
        metrics: { kind: 'custom', content: METRIC_TYPES.has(entry.type) ? <MetricsTab entry={entry} /> : null },
        live: { kind: 'custom', content: LIVE_TYPES.has(entry.type) ? <LiveTab entry={entry} /> : null },
        host: { kind: 'custom', content: HOST_TYPES.has(entry.type) ? <HostTab entry={entry} /> : null },
        json: { kind: 'custom', content: <JsonTab entry={entry} />, fill: true },
      },
    };
  }

  const source: DetailSource = { state: status, view: detail, refreshing: view.refreshing, refresh: view.refresh ?? NOTHING };
  const record = entry !== undefined && status.kind === 'ready' ? entry.record : undefined;
  const target = entry === undefined || detail === undefined ? undefined : deleteCommandOf(kind, entry)?.target;
  return {
    scope: [connectionFace(connection)],
    source,
    resourceReference: detail === undefined ? undefined : entry?.record.record.reference,
    record: record === undefined ? undefined : () => record,
    ...(target === undefined ? {} : { deleteTarget: () => target }),
  };
}

/** The page of one object of a type as the plugin contributes it (`contributionV1.pages`). */
export function detailPage(kind: KindDefinition): DetailPageV1 {
  return {
    kind: 'detail',
    resourceType: typeKeyOf(kind),
    definition: {
      kind: kind.kind,
      tile: { icon: kind.tile.icon, tone: kind.tile.tone, type: typeKeyOf(kind) },
      identity: { name: 'id' },
      list: { page: kind.page, label: kind.nouns.other },
      tabs: tabsOf(kind.type),
    },
    usePage: (context) => useKindDetailPage(kind, context),
  };
}


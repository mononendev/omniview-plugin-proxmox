import { Button, DataView, KindTile, Notice, PageHeader, ResourceCard, SearchField, Stack, Status, WorkspaceToolbar, useMenu, type DataViewState, type MenuItem, type ResourceCardMetric } from '@omniviewdev/kit';
import type { ConnectionOpenOptionsV1, ConnectionV1, ConnectionVerbResultV1, ConnectionsHostV1, CustomPageContextV1, CustomPageV1 } from '@omniviewdev/runtime/ui/pages/v1';
import { useMemo, useState, useSyncExternalStore } from 'react';

import { RESOURCE_KEYS } from '../constants';
import { useKindRows } from '../data/useKindRows';
import { PLUGIN_NAME, TILE } from '../plugin';
import { summarizeCluster } from '../utils/clusterSummary';
import { formatPercent } from '../utils/format';

import { useClusterFiles, type ClusterFile } from './files';
import { narrowed, rowsOf, standingCounts, type ConnectionRow, type Standing } from './model';

// The Clusters page: the plugin's connections (the clusters and standalone nodes of its config files) as the host reads them and in the host's own words, a card each: the API URL it uses (under the
// name, when nothing more urgent is to be said there), a warning where it does not verify the server's certificate, and, once connected, how many nodes and guests are up and how full the cluster's memory
// is: the kit's ResourceCard holds three figures at most and throws on more. Each card is offered what the host can do to
// it: Open (the host starts it first) and Check, and in its menu Connect, Disconnect and Open in a new tab. The page holds no state of a connection: the host's list is the state, and a verb's answer is a line under
// the header.

/** The id of the Clusters page, which the first entry of the sidebar opens. */
export const CLUSTERS_PAGE = 'clusters';

type Verb = 'connect' | 'check' | 'disconnect';
const VERB_LABELS: Readonly<Record<Verb, string>> = { connect: 'Connect', check: 'Check', disconnect: 'Disconnect' };
const STANDING_LABELS: Readonly<Record<Standing, string>> = { connected: 'Connected', attention: 'Needs attention', disconnected: 'Disconnected' };

/** What the page says of the answer a verb got: nothing when the person said no, the connection healthy after a check, or the host's own sentence. */
type Answer = { readonly tone: 'success' | 'warning'; readonly text: string; readonly title?: string | undefined; readonly retry?: (() => void) | undefined };

function answerOf(verb: Verb, name: string, result: ConnectionVerbResultV1): Answer | undefined {
  if (result.ok) return verb === 'check' ? { tone: 'success', text: `${name} is healthy` } : undefined;
  return result.cancelled === true ? undefined : { tone: 'warning', text: `${name}: ${result.reason}` };
}

/** Opens a connection (the host starts it first) and tells the page what came of it: a failure is `Couldn't open <name>` with the host's cause, and a Retry. */
function open(connections: ConnectionsHostV1, connection: Pick<ConnectionV1, 'key' | 'name'>, say: (answer: Answer | undefined) => void, options?: ConnectionOpenOptionsV1): void {
  say(undefined);
  void (options === undefined ? connections.open(connection.key) : connections.open(connection.key, options)).then((result) => {
    say(result.ok ? undefined : { tone: 'warning', title: `Couldn't open ${connection.name}`, text: result.reason, retry: () => open(connections, connection, say, options) });
  });
}

/** Runs a verb on a connection and tells the page what came of it. The host's own list shows the new state: the page keeps none. */
function run(connections: ConnectionsHostV1, verb: Verb, connection: Pick<ConnectionV1, 'key' | 'name'>, say: (answer: Answer | undefined) => void): void {
  void connections[verb](connection.key).then((result) => {
    say(answerOf(verb, connection.name, result));
  });
}

/** The items of the menu a connection's card opens (right click, the Menu key, Shift+F10), for the connection whose key the host resolves. */
const itemsOf =
  (connections: ConnectionsHostV1, say: (answer: Answer | undefined) => void) =>
  (key: string | undefined): readonly MenuItem[] | undefined => {
    const connection = key === undefined ? undefined : connections.getSnapshot().connections.find((candidate) => candidate.key === key);
    if (connection === undefined) return undefined;
    const connected = connection.state === 'connected';
    return [
      { kind: 'action', id: 'open', label: 'Open', onSelect: () => open(connections, connection, say) },
      { kind: 'action', id: 'open-new', label: 'Open in new tab', onSelect: () => open(connections, connection, say, { newTab: true }) },
      { kind: 'separator', id: 'verbs' },
      connected
        ? { kind: 'action', id: 'disconnect', label: VERB_LABELS.disconnect, icon: 'unplug', onSelect: () => run(connections, 'disconnect', connection, say) }
        : { kind: 'action', id: 'connect', label: VERB_LABELS.connect, icon: 'plug', onSelect: () => run(connections, 'connect', connection, say) },
      { kind: 'action', id: 'check', label: VERB_LABELS.check, onSelect: () => run(connections, 'check', connection, say) },
    ];
  };

/** The muted line under a card's name: the host's reason when its last start failed, else the connection's description, else the API URL. */
const metaOf = ({ connection, cluster }: ConnectionRow): string | undefined => connection.reason ?? connection.description ?? (cluster.insecure ? 'TLS verification disabled' : cluster.url);

/** The figures of a connected cluster, three at most: nodes online, guests running, memory used. Read only while the connection is connected; it starts nothing. */
function useClusterFigures(connection: ConnectionV1): readonly ResourceCardMetric[] {
  const reading = connection.state === 'connected' ? connection.key : undefined;
  const nodes = useKindRows(RESOURCE_KEYS.node, reading, { startOnce: false });
  const vms = useKindRows(RESOURCE_KEYS.virtualMachine, reading, { startOnce: false });
  const containers = useKindRows(RESOURCE_KEYS.container, reading, { startOnce: false });
  const summary = useMemo(
    () => summarizeCluster(nodes.entries.map((entry) => entry.data), vms.entries.map((entry) => entry.data), containers.entries.map((entry) => entry.data)),
    [nodes.entries, vms.entries, containers.entries],
  );
  if (reading === undefined || !nodes.complete || !vms.complete || !containers.complete) return [];
  const { virtualMachines: vm, containers: ct } = summary;
  return [
    { label: 'Nodes', value: `${summary.nodes.up}/${summary.nodes.total} online` },
    { label: 'Guests', value: `${vm.up + ct.up}/${vm.total + ct.total} running` },
    // The percentage alone: a card's three columns leave a meter beside it too little room at 1280 px.
    ...(summary.memory === undefined ? [] : [{ label: 'Memory', value: formatPercent(summary.memory) }]),
  ];
}

type CardProps = { readonly row: ConnectionRow; readonly connections: ConnectionsHostV1; readonly menu: string; readonly say: (answer: Answer | undefined) => void };

export function Card({ row, connections, menu, say }: CardProps) {
  const { connection, cluster } = row;
  const figures = useClusterFigures(connection);
  const busy = connection.busy === undefined ? undefined : connection.word;
  const connected = connection.state === 'connected';
  return (
    <ResourceCard
      title={connection.name}
      lead={<KindTile icon={TILE.icon} tone={TILE.tone} size={20} />}
      status={<Status role={connection.busy === undefined ? connection.role : 'progress'}>{busy ?? connection.word}</Status>}
      meta={metaOf(row)}
      metrics={figures}
      tone={connection.role === 'error' ? 'error' : connection.role === 'attention' || cluster.insecure ? 'warning' : undefined}
      menu={{ id: menu, key: connection.key }}
      actions={
        <>
          <Button size="row" icon="arrow-right" {...(busy === undefined ? {} : { disabledReason: busy })} onClick={() => open(connections, connection, say)}>
            Open
          </Button>
          {connected ? (
            <Button size="row" variant="ghost" icon="unplug" {...(busy === undefined ? {} : { disabledReason: busy })} onClick={() => run(connections, 'disconnect', connection, say)}>
              Disconnect
            </Button>
          ) : (
            <Button size="row" variant="ghost" icon="plug" {...(busy === undefined ? {} : { disabledReason: busy })} onClick={() => run(connections, 'connect', connection, say)}>
              Connect
            </Button>
          )}
        </>
      }
    />
  );
}

/** What the body says: the cards, reading the host's list, a list that could not be read, no cluster at all, or none that the search and the filter leave. */
function bodyState(loaded: boolean, failed: boolean, total: number, shown: number, refresh: () => void, settings: CustomPageContextV1['settings']): DataViewState {
  if (!loaded) return { kind: 'loading' };
  if (total === 0) {
    return failed
      ? { kind: 'error', title: 'The clusters could not be read', onRetry: refresh }
      : { kind: 'empty', title: 'No Proxmox VE clusters configured', hint: "Clusters are read from the config files listed in this plugin's settings.", ...(settings === undefined ? {} : { action: { label: 'Open settings', onSelect: () => settings.open() } }) };
  }
  return shown === 0 ? { kind: 'no-match', title: 'No connections match' } : { kind: 'ready' };
}

/** What a file that gave no cluster says of itself, and what helps. */
export function FileNotice({ file, retry }: { readonly file: ClusterFile; readonly retry: () => void }) {
  if (file.state === 'read') {
    return (
      <>
        {file.ssh.map((section) => (
          <Notice key={section.cluster} tone="warning" title={`${section.cluster}: the ssh section was refused`}>
            {`${section.reason}. The cluster does not connect until it is fixed, or removed.`}
          </Notice>
        ))}
      </>
    );
  }
  if (file.state === 'missing') return <Notice tone="info" title={`${file.file} does not exist`}>The settings of the plugin name this file. Create it, or remove it from the settings.</Notice>;
  return (
    <Notice tone="error" title={`${file.file} was not loaded`} actions={<Button size="row" onClick={retry}>Read again</Button>}>
      {`${file.reason}. No cluster of any file is listed until it is fixed.${file.newer ? ' The key is misspelled, or the file was written for a newer version of this plugin: update the plugin, and restart Omniview if it was just updated.' : ''}`}
    </Notice>
  );
}

function Clusters({ context }: { readonly context: CustomPageContextV1 }) {
  const { connections, settings } = context;
  const view = useSyncExternalStore(connections.subscribe, connections.getSnapshot);
  const [answer, setAnswer] = useState<Answer | undefined>(undefined);
  const [standing, setStanding] = useState<Standing | null>(null);
  const [query, setQuery] = useState('');
  const menu = useMenu(itemsOf(connections, setAnswer));
  const rows = useMemo(() => rowsOf(view.connections), [view.connections]);
  const counts = useMemo(() => standingCounts(rows), [rows]);
  const shown = useMemo(() => narrowed(rows, standing, query), [rows, standing, query]);
  // The files are read again whenever the host has read its list, and on a press.
  const [asked, setAsked] = useState(0);
  const { files, failed: unread } = useClusterFiles(view.loaded, `${asked} ${view.failed} ${view.connections.map((connection) => connection.key).join(' ')}`);
  const refresh = () => {
    void connections.refresh().finally(() => setAsked((n) => n + 1));
  };

  const header = (
    <Stack gap={8}>
      <PageHeader title={PLUGIN_NAME} subtitle="Clusters and nodes" tile={TILE} commands={{ utility: { id: 'refresh', label: 'Refresh connections', icon: 'refresh', onSelect: refresh } }} />
      {view.failed && view.connections.length > 0 ? (
        <Notice tone="warning" actions={<Button size="row" onClick={refresh}>Try again</Button>}>
          Couldn't refresh connections
        </Notice>
      ) : null}
      {unread === undefined || rows.length > 0 ? null : <Notice tone="warning" title="Why a cluster is not listed could not be read">{unread}</Notice>}
      {files.map((file) => (
        <FileNotice key={file.file} file={file} retry={refresh} />
      ))}
      {answer === undefined ? null : (
        <Notice
          tone={answer.tone}
          {...(answer.title === undefined ? {} : { title: answer.title })}
          live="status"
          actions={answer.retry === undefined ? undefined : <Button size="row" onClick={answer.retry}>Retry</Button>}
          dismiss={{ label: 'Dismiss', onDismiss: () => setAnswer(undefined) }}
        >
          {answer.text}
        </Notice>
      )}
    </Stack>
  );

  return (
    <DataView<ConnectionRow>
      label="Connections"
      header={header}
      quickFilters={{
        label: 'Connection state',
        total: rows.length,
        filters: counts.map(([id, count]) => ({ id, label: STANDING_LABELS[id], count })),
        selected: standing,
        onSelect: (id) => setStanding(id === null || id === standing ? null : (id as Standing)),
      }}
      toolbar={
        <WorkspaceToolbar label="Connection tools">
          <SearchField label="Filter connections" placeholder="Filter connections" value={query} onValueChange={setQuery} />
        </WorkspaceToolbar>
      }
      cards={{ items: shown, getKey: (row) => row.connection.key, renderCard: (row) => <Card row={row} connections={connections} menu={menu} say={setAnswer} /> }}
      footer={{ shown: shown.length, total: { kind: 'exact', value: rows.length }, noun: 'connection', plural: 'connections' }}
      state={bodyState(view.loaded, view.failed || files.some((file) => file.state === 'failed'), rows.length, shown.length, refresh, settings)}
    />
  );
}

/** The Clusters page: read in no connection, it fills its pane with one collection. */
export const clustersPage = { kind: 'custom', scope: 'plugin', title: 'Clusters', icon: TILE.icon, layout: 'pane', Body: Clusters } satisfies CustomPageV1;

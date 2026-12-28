import { Button, DataView, KindTile, Meter, Notice, PageHeader, ResourceCard, SearchField, Stack, Status, WorkspaceToolbar, useMenu, type DataViewState, type MenuItem, type ResourceCardMetric } from '@omniviewdev/kit';
import type { ConnectionOpenOptionsV1, ConnectionV1, ConnectionVerbResultV1, ConnectionsHostV1, CustomPageContextV1, CustomPageV1 } from '@omniviewdev/runtime/ui/pages/v1';
import { useMemo, useState, useSyncExternalStore } from 'react';

import { RESOURCE_KEYS } from '../constants';
import { useKindRows } from '../data/useKindRows';
import { PLUGIN_NAME, TILE } from '../plugin';
import { summarizeCluster } from '../utils/clusterSummary';
import { formatPercent } from '../utils/format';

import { narrowed, rowsOf, standingCounts, type ConnectionRow, type Standing } from './model';

// The plugin's landing: the plugin's connections (the clusters and standalone nodes of its config files) as the host reads them and in the host's own words, a card each: the API URL and token it
// uses, a warning where it does not verify the server's certificate, and, once connected, how many nodes, VMs and containers are up and how busy the cluster is. Each card is offered what the host can do to
// it: Open (the host starts it first) and Check, and in its menu Connect, Disconnect and Open in a new tab. The page holds no state of a connection: the host's list is the state, and a verb's answer is a line under
// the header.

/** The id of the plugin's landing: the page the window opens when the plugin is opened and no connection is named (`landing` of the contribution). */
export const LANDING_PAGE = 'landing';

type Verb = 'connect' | 'check' | 'disconnect';
const VERB_LABELS: Readonly<Record<Verb, string>> = { connect: 'Connect', check: 'Check', disconnect: 'Disconnect' };
const STANDING_LABELS: Readonly<Record<Standing, string>> = { connected: 'Connected', disconnected: 'Disconnected' };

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

/** The muted line under a card's name: the host's reason when its last start failed, else the connection's description. */
const metaOf = ({ connection, cluster }: ConnectionRow): string | undefined => connection.reason ?? connection.description ?? (cluster.insecure ? 'TLS verification disabled' : undefined);

const USAGE_TONES = (fraction: number) => (fraction >= 0.85 ? 'error' : fraction >= 0.6 ? 'warning' : 'success');

/** A usage meter with its percentage. */
function Usage({ label, fraction }: { readonly label: string; readonly fraction: number }) {
  return <Meter label={label} max={1} size="micro" parts={[{ value: Math.min(fraction, 1), label, tone: USAGE_TONES(fraction) }]} valueText={formatPercent(fraction)} />;
}

/** The figures of a connected cluster: what the cards of the old Omniview Home showed. Read only while the connection is connected; it starts nothing. */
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
  return [
    { label: 'Nodes', value: `${summary.nodes.up}/${summary.nodes.total} online` },
    { label: 'VMs', value: `${summary.virtualMachines.up}/${summary.virtualMachines.total} running` },
    { label: 'Containers', value: `${summary.containers.up}/${summary.containers.total} running` },
    ...(summary.cpu === undefined ? [] : [{ label: 'CPU', value: <Usage label="CPU" fraction={summary.cpu} /> }]),
    ...(summary.memory === undefined ? [] : [{ label: 'Memory', value: <Usage label="Memory" fraction={summary.memory} /> }]),
  ];
}

type CardProps = { readonly row: ConnectionRow; readonly connections: ConnectionsHostV1; readonly menu: string; readonly say: (answer: Answer | undefined) => void };

function Card({ row, connections, menu, say }: CardProps) {
  const { connection, cluster } = row;
  const figures = useClusterFigures(connection);
  const busy = connection.busy === undefined ? undefined : connection.word;
  const identity: ResourceCardMetric[] = [
    ...(cluster.url === undefined ? [] : [{ label: 'API URL', value: cluster.url }]),
    ...(cluster.tokenId === undefined ? [] : [{ label: 'Token', value: cluster.tokenId }]),
  ];
  const connected = connection.state === 'connected';
  return (
    <ResourceCard
      title={connection.name}
      lead={<KindTile icon={TILE.icon} tone={TILE.tone} size={20} />}
      status={<Status role={connection.busy === undefined ? connection.role : 'progress'}>{busy ?? connection.word}</Status>}
      meta={metaOf(row)}
      metrics={[...identity, ...figures]}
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
      ? { kind: 'error', title: "Couldn't read connections", onRetry: refresh }
      : { kind: 'empty', title: 'No Proxmox VE clusters configured', hint: "Clusters are read from the config files listed in this plugin's settings.", ...(settings === undefined ? {} : { action: { label: 'Open settings', onSelect: () => settings.open() } }) };
  }
  return shown === 0 ? { kind: 'no-match' } : { kind: 'ready' };
}

function Landing({ context }: { readonly context: CustomPageContextV1 }) {
  const { connections, settings } = context;
  const view = useSyncExternalStore(connections.subscribe, connections.getSnapshot);
  const [answer, setAnswer] = useState<Answer | undefined>(undefined);
  const [standing, setStanding] = useState<Standing | null>(null);
  const [query, setQuery] = useState('');
  const menu = useMenu(itemsOf(connections, setAnswer));
  const rows = useMemo(() => rowsOf(view.connections), [view.connections]);
  const counts = useMemo(() => standingCounts(rows), [rows]);
  const shown = useMemo(() => narrowed(rows, standing, query), [rows, standing, query]);
  const refresh = () => {
    void connections.refresh();
  };

  const header = (
    <Stack gap={8}>
      <PageHeader title={PLUGIN_NAME} subtitle="Clusters and nodes" tile={TILE} commands={{ utility: { id: 'refresh', label: 'Refresh connections', icon: 'refresh', onSelect: refresh } }} />
      {view.failed && view.connections.length > 0 ? (
        <Notice tone="warning" actions={<Button size="row" onClick={refresh}>Try again</Button>}>
          Couldn't refresh connections
        </Notice>
      ) : null}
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
      state={bodyState(view.loaded, view.failed, rows.length, shown.length, refresh, settings)}
    />
  );
}

/** The landing: a page read in no connection, which fills its pane with one collection. */
export const landingPage = { kind: 'custom', scope: 'plugin', title: PLUGIN_NAME, icon: TILE.icon, layout: 'pane', Body: Landing } satisfies CustomPageV1;

import { GraphCanvas } from '@omniviewdev/kit';
import type { CustomPageContextV1, CustomPageV1 } from '@omniviewdev/runtime/ui/pages/v1';
import { parseAppError, type GraphNeighbourhood } from '@omniviewdev/runtime/ui/v2';
import { useEffect, useMemo, useRef, useState } from 'react';

import { CLUSTERS_PAGE } from '../clusters/page';
import { CLUSTER_GONE_TEXT, NO_CLUSTER_TITLE, useChosenConnection } from '../connection/chosen';
import { PLUGIN_ID, RESOURCE_KEYS } from '../constants';
import { useClusterObjects } from '../data/useClusterObjects';

import { GRAPH_KINDS, pageOf, topologyOf } from './model';

/** The id of the topology page. */
export const TOPOLOGY_PAGE = 'topology';

const LOADING = { state: 'loading' } as const;
const NO_GRAPHS: readonly GraphNeighbourhood[] = [];

type Read = { readonly state: 'loading' } | { readonly state: 'failed'; readonly message: string } | { readonly state: 'ready'; readonly graphs: readonly GraphNeighbourhood[] };

/**
 * The topology of a connection: every node of the cluster with the guests running on it and its storage, and which storage holds each guest's disks. Each node's group is that node's upstream
 * neighbourhood in the host's relationship graph; a node of the canvas opens its object.
 */
function Topology({ context }: { readonly context: CustomPageContextV1 }) {
  const { plugin, route, graph } = context;
  const connection = useChosenConnection(plugin, route.connection);
  const connectionID = connection.chosen?.id;
  const cluster = useClusterObjects(connectionID, { startOnce: false });
  const [selected, setSelected] = useState<string | undefined>(undefined);
  const [attempt, setAttempt] = useState(0);
  const [answered, setAnswered] = useState<{ readonly key: string; readonly read: Read } | undefined>(undefined);
  const nodes = useMemo(() => [...cluster.objects.values()].filter((entry) => entry.type === RESOURCE_KEYS.node), [cluster.objects]);
  // The graph is read again when the set of nodes changes, not on each delivery of a record.
  const identity = nodes.map((entry) => entry.id).join('\n');
  const latest = useRef(nodes);
  useEffect(() => {
    latest.current = nodes;
  });
  const key = `${connectionID ?? ''}\n${identity}\n${attempt}`;
  const read: Read = answered?.key === key ? answered.read : LOADING;
  useEffect(() => {
    if (graph === undefined || connectionID === undefined || identity === '') return undefined;
    const abort = new AbortController();
    const targets = latest.current;
    Promise.all(
      targets.map((node) =>
        graph.neighbourhood({ target: { pluginID: PLUGIN_ID, route: { connection: connectionID }, reference: node.record.record.reference }, up: 2, down: 0 }, { signal: abort.signal }),
      ),
    )
      .then((graphs) => {
        if (!abort.signal.aborted) setAnswered({ key, read: { state: 'ready', graphs } });
      })
      .catch((error: unknown) => {
        if (!abort.signal.aborted) setAnswered({ key, read: { state: 'failed', message: parseAppError(error).detail } });
      });
    return () => abort.abort();
    // The nodes are read when the effect runs (`latest`); `identity` says when they are other nodes.
  }, [graph, connectionID, identity, key]);

  const topology = useMemo(() => topologyOf(cluster.objects, read.state === 'ready' ? read.graphs : NO_GRAPHS), [cluster.objects, read]);
  const label = 'Topology of the cluster: guests by node, linked to the storage holding their disks';
  // With no connection to read, the reads below stay loading.
  if (connectionID === undefined && !connection.pending) {
    return route.connection === undefined ? <GraphCanvas label={label} state="empty" icon="network" title={NO_CLUSTER_TITLE} hint="The Clusters page says why." {...(context.openPage === undefined ? {} : { action: { label: 'Open the Clusters page', onSelect: () => context.openPage?.({ page: CLUSTERS_PAGE }) } })} /> : <GraphCanvas label={label} state="empty" icon="network" title="Cluster not found" hint={CLUSTER_GONE_TEXT} />;
  }
  if (cluster.error !== undefined) return <GraphCanvas label={label} state="failed" title="Failed to load the cluster" message={cluster.error} onRetry={() => void cluster.refresh()} />;
  if (cluster.loading) return <GraphCanvas label={label} state="loading" />;
  if (nodes.length === 0) return <GraphCanvas label={label} state="empty" icon="network" title="No nodes" hint="Connect to the cluster to see its topology." />;
  if (read.state === 'failed') return <GraphCanvas label={label} state="failed" title="Failed to read the relationships" message={read.message} onRetry={() => setAttempt((n) => n + 1)} />;
  const open = (id: string) => {
    const entry = cluster.objects.get(id);
    const page = entry === undefined ? undefined : pageOf(entry.type);
    if (page !== undefined) context.openPage?.({ page, params: { id } });
  };
  return (
    <GraphCanvas
      state="ready"
      label={label}
      nodes={topology.nodes}
      edges={topology.edges}
      groups={topology.groups}
      kinds={GRAPH_KINDS}
      nouns={{ node: { noun: 'resource', plural: 'resources' }, edge: { noun: 'disk link', plural: 'disk links' } }}
      layout="flow"
      direction="right"
      selectedId={selected}
      status={read.state === 'loading' ? 'Reading relationships…' : undefined}
      onSelect={setSelected}
      onActivate={open}
    />
  );
}

/** The topology page: a page of a connection, whose root is the canvas, which fills the frame. */
export const topologyPage = { kind: 'custom', scope: 'connection', title: 'Topology', icon: 'network', layout: 'pane', Body: Topology } satisfies CustomPageV1;


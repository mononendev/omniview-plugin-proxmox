import type { OverviewPageV1, ContextV1, DetailPageViewV1, DetailSection, DetailSource, DetailState } from '@omniviewdev/runtime/ui/pages/v1';
import { useConnectionFindings, useConnectionReadiness, useResourceTypes } from '@omniviewdev/runtime/ui/v2';
import { useMemo } from 'react';

import { connectionFace, useChosenConnection } from '../connection/chosen';
import { PLUGIN_ID, RESOURCE_KEYS } from '../constants';
import { useClusterObjects } from '../data/useClusterObjects';
import { useKindRows } from '../data/useKindRows';
import { TILE } from '../plugin';
import { summarizeCephStatus } from '../utils/cephStatus';
import { analyzeCluster } from '../utils/clusterOverview';

import { overviewSections } from './sections';

/** The id of the page a connection opens: `home` of the contribution, and the first entry of the sidebar. */
export const OVERVIEW_PAGE = 'overview';

const TITLE = 'Summary';
const NO_SECTIONS: readonly DetailSection[] = [];
const refreshNothing = (): Promise<void> => Promise.resolve();

/**
 * The overview's one data hook: the connection's capacity, workload counts, per-node load, storage and busiest guests, all from the watched `/cluster/resources` types (refreshed as they are), its health as the plugin's
 * checks found it, plus `ceph status` on clusters where connecting found Ceph. A connection that is not connected says so and offers Connect: a page never starts a connection by being opened.
 */
export function useOverviewPage({ plugin, route, findings }: ContextV1): DetailPageViewV1 {
  const connection = useChosenConnection(plugin, route.connection);
  const connectionID = connection.chosen?.id;
  const readiness = useConnectionReadiness({ pluginID: PLUGIN_ID, connectionID: connectionID ?? '', enabled: connectionID !== undefined });
  const connected = readiness.phase === 'connected';
  const reading = connected ? connectionID : undefined;
  const cluster = useClusterObjects(reading, { startOnce: false });
  // The catalog has the Ceph types only when connecting found Ceph.
  const { resourceTypes } = useResourceTypes({ pluginID: PLUGIN_ID, route: { connection: connectionID ?? '' }, enabled: reading !== undefined });
  const hasCeph = resourceTypes.data?.some((type) => type.type === RESOURCE_KEYS.cephCluster) === true;
  const ceph = useKindRows(RESOURCE_KEYS.cephCluster, hasCeph ? reading : undefined, { startOnce: false });
  const { nodes, storage, virtualMachines, containers } = cluster;
  const overview = useMemo(() => analyzeCluster(nodes, storage, virtualMachines, containers), [nodes, storage, virtualMachines, containers]);
  const cephStatus = ceph.entries[0]?.data;
  const summary = useMemo(() => (cephStatus === undefined || ceph.state.kind === 'failed' ? undefined : summarizeCephStatus(cephStatus)), [cephStatus, ceph.state.kind]);
  const stale = cluster.error !== undefined;
  // What the plugin's checks found on the connection: the one judge of what is wrong.
  const found = useConnectionFindings(findings, reading === undefined ? undefined : { connection: reading });

  let state: DetailState;
  let sections: readonly DetailSection[] = NO_SECTIONS;
  if (connectionID === undefined) {
    state = connection.pending ? { kind: 'loading' } : { kind: 'failed', message: 'No connection to read.' };
  } else if (!connected) {
    const name = connection.named ?? 'The connection';
    state = { kind: 'ready' };
    sections = [
      {
        kind: 'list',
        id: 'not-connected',
        title: 'Not connected',
        placement: 'main',
        action: { label: 'Connect', icon: 'plug', onSelect: () => void readiness.connect() },
        rows: [
          {
            id: 'not-connected',
            lead: { kind: 'status', label: readiness.phase === 'connecting' || readiness.phase === 'checking' ? 'Connecting' : 'Disconnected', role: readiness.phase === 'connecting' || readiness.phase === 'checking' ? 'progress' : 'stopped' },
            title: { kind: 'text', text: `${name} is not connected` },
            detail: readiness.message ?? "Connect to see the cluster's health, capacity and workloads.",
          },
        ],
      },
    ];
  } else if (cluster.error !== undefined && cluster.objects.size === 0) {
    state = { kind: 'failed', message: cluster.error, retry: () => void cluster.refresh() };
  } else if (cluster.loading && cluster.objects.size === 0) {
    state = { kind: 'loading' };
  } else {
    state = { kind: 'ready' };
    sections = overviewSections(overview, summary, stale, found);
  }

  const guestCount = overview.summary.virtualMachines.total + overview.summary.containers.total;
  const source: DetailSource = {
    state,
    view:
      state.kind === 'ready'
        ? {
            ...(connected ? { state: { label: stale ? 'Stale' : 'Connected', role: stale ? ('attention' as const) : ('healthy' as const) } } : {}),
            facts: connected ? [{ text: `${overview.summary.nodes.total} ${overview.summary.nodes.total === 1 ? 'node' : 'nodes'}` }, { text: `${guestCount} ${guestCount === 1 ? 'guest' : 'guests'}` }, { text: 'refreshed every 10 s' }] : [],
            tabs: { overview: { kind: 'overview', sections } },
          }
        : undefined,
    refreshing: connected && cluster.loading,
    refresh: connected ? cluster.refresh : refreshNothing,
  };
  return { scope: [connectionFace(connection)], source };
}

/** The overview as the plugin contributes it (`contributionV1.pages.overview`): the page a connection opens on. */
export const overviewPage = {
  kind: 'overview',
  definition: { title: TITLE, tile: { icon: 'layout-dashboard', tone: TILE.tone }, tabs: [{ id: 'overview', label: 'Summary' }] },
  usePage: useOverviewPage,
} satisfies OverviewPageV1;

import type { SidebarContextV1, SidebarNodeV1 } from '@omniviewdev/runtime/ui/pages/v1';
import { useResourceTypes } from '@omniviewdev/runtime/ui/v2';
import { useMemo, useSyncExternalStore } from 'react';

import { useChosenConnection } from './connection/chosen';
import { PLUGIN_ID, RESOURCE_KEYS } from './constants';
import { CATEGORY_ORDER, type Category } from './kinds/definition';
import { KINDS } from './kinds';
import { typeKeyOf } from './kinds/list';
import { LANDING_PAGE } from './landing/page';
import { OVERVIEW_PAGE } from './overview/page';
import { TOPOLOGY_PAGE } from './topology/page';

const CATEGORY_ICONS: Readonly<Record<Category, SidebarNodeV1['icon']>> = { Compute: 'layers', Cluster: 'server', Ceph: 'database', Activity: 'list-checks' };

/** The skeleton of a page of a connection: the summary and the topology first, then the types by category. Ceph's entries are in it until the catalog says the connection has no Ceph. */
export function resourceNodes(ceph = true): readonly SidebarNodeV1[] {
  const categories = CATEGORY_ORDER.filter((category) => ceph || category !== 'Ceph').map((category): SidebarNodeV1 => ({
    id: `category:${category}`,
    label: category,
    icon: CATEGORY_ICONS[category],
    expanded: category !== 'Activity',
    children: KINDS.filter((kind) => kind.category === category).map((kind): SidebarNodeV1 => ({ id: kind.page, label: kind.nouns.other, icon: kind.tile.icon, visual: typeKeyOf(kind) })),
  }));
  return [
    { id: OVERVIEW_PAGE, label: 'Summary', icon: 'layout-dashboard' },
    { id: TOPOLOGY_PAGE, label: 'Topology', icon: 'network' },
    ...categories,
  ];
}

/** The navigator of the landing: its own entry, then the connections in the host's order, each of which opens it (the host starts it first), with a badge while it is not connected. */
function navigatorOf(view: ReturnType<SidebarContextV1['connections']['getSnapshot']>): readonly SidebarNodeV1[] | undefined {
  if (!view.loaded) return undefined;
  return [
    { id: LANDING_PAGE, label: 'Clusters', icon: 'house' },
    ...view.connections.map(
      (connection): SidebarNodeV1 => ({ id: `connection:${connection.key}`, label: connection.name, icon: 'server', connection: connection.key, ...(connection.state === 'connected' ? {} : { status: { role: connection.role, label: connection.word } }) }),
    ),
  ];
}

/**
 * The sidebar's data hook. On a page of a connection it answers the skeleton without the Ceph entries when the connection's catalog has no Ceph types (Ceph is decided once, when connecting); until the
 * catalog is known the skeleton stays. On the landing, which is read in no connection, the sidebar is the navigator.
 */
export function useSidebarNodes({ plugin, route, connections }: SidebarContextV1): readonly SidebarNodeV1[] | undefined {
  const landing = route.page === LANDING_PAGE;
  const { chosen } = useChosenConnection(plugin, route.connection);
  const connection = landing ? undefined : chosen?.id;
  const { resourceTypes } = useResourceTypes({ pluginID: PLUGIN_ID, route: { connection: connection ?? '' }, enabled: connection !== undefined });
  const view = useSyncExternalStore(connections.subscribe, connections.getSnapshot);
  const known = resourceTypes.data !== undefined;
  const ceph = resourceTypes.data?.some((type) => type.type === RESOURCE_KEYS.cephCluster) === true;
  const resources = useMemo(() => (connection !== undefined && known ? resourceNodes(ceph) : undefined), [connection, known, ceph]);
  const navigator = useMemo(() => (landing ? navigatorOf(view) : undefined), [landing, view]);
  return landing ? navigator : resources;
}

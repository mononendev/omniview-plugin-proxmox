import type { ContributionV1, PageV1 } from '@omniviewdev/runtime/ui/pages/v1';

import { KINDS, kindOf } from './kinds';
import { detailPage } from './kinds/detail';
import { listPage } from './kinds/list';
import { CLUSTERS_PAGE, clustersPage } from './clusters/page';
import { OVERVIEW_PAGE, overviewPage } from './overview/page';
import { PLUGIN_NAME, TILE } from './plugin';
import { PROVIDER } from './constants';
import { resourceNodes, useSidebarNodes } from './sidebar';
import { TOPOLOGY_PAGE, topologyPage } from './topology/page';

/** Every page of the plugin by its id: the clusters, the connection's summary and topology, and for each type its list and the page of one object. */
function pages(): Readonly<Record<string, PageV1>> {
  return {
    [CLUSTERS_PAGE]: clustersPage,
    [OVERVIEW_PAGE]: overviewPage,
    [TOPOLOGY_PAGE]: topologyPage,
    ...Object.fromEntries(KINDS.flatMap((kind) => [[kind.page, listPage(kind)], [kind.detailPage, detailPage(kind)]])),
  };
}

// The bundle's one export: what this plugin contributes to the new shell (contribution contract, version 1). The host loads `assets/entry.js`, reads this value and builds the frame from it; the plugin
// never imports the shell.
//
// The plugin opens on the SUMMARY of a connection (`overview/`), which starts the connection. It declares no `landing`, because the window would then open that page also when there is one cluster and nothing
// to choose: without it the window opens the only connection, or the one used last of several, or its Home when none was used. The CLUSTERS page (`clusters/`) has the connections, a card each, with what can
// be done to each; the first entry of the sidebar opens it. Then come the summary, the topology and the types by category. Each type's list and the page of one of its objects are made by ONE generic
// engine (`kinds/`) from the type's definition; their actions are the host's, made from the backend's descriptors. A search result opens the page of its object (`palette`).
export const contributionV1 = {
  plugin: { name: PLUGIN_NAME, accent: TILE.tone },
  rail: { icon: TILE.icon, label: PLUGIN_NAME },
  sidebar: { label: `${PLUGIN_NAME} resources`, title: PLUGIN_NAME, pluginScope: { title: 'Clusters', label: `${PLUGIN_NAME} clusters` }, nodes: resourceNodes(), useNodes: useSidebarNodes },
  pages: pages(),
  home: OVERVIEW_PAGE,
  palette: {
    resourceTarget: ({ provider, type, id }) => {
      const kind = provider === PROVIDER ? kindOf(type) : undefined;
      return kind === undefined ? undefined : { page: kind.detailPage, params: { id } };
    },
  },
} satisfies ContributionV1;


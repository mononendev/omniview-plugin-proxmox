import type { ShellScopeFace } from '@omniviewdev/runtime/ui/pages/v1';
import { useConnections, type Connection } from '@omniviewdev/runtime/ui/v2';

// The connection a page of this plugin reads, and how its scope lane names it. A connection is a cluster or a standalone node of the plugin's config files: its ID is a key and a route, its NAME is what
// a person reads. The frame prints names and never ids.

export type PageConnection = {
  /** The connection the page reads. Absent while the plugin's connections are on their way, when the plugin has none, and when the route names one that the plugin does not have. Its `id` is the key the page reads by; never print it. */
  readonly chosen: Connection | undefined;
  /** The plugin's connections are on their way. */
  readonly pending: boolean;
  /** The name the frame gives the connection (the scope lane, the status bar's path). */
  readonly named: string | undefined;
};

/** What a connection is called when it has no name. */
const UNNAMED = 'Unnamed';

/** The separator between a connection's name and the word that tells it from another connection of the same name. */
const WHERE_SEPARATOR = ' \u00B7 ';

function text(value: unknown): string {
  return typeof value === 'string' ? value.trim() : '';
}

type Nameable = { readonly name?: string | undefined; readonly description?: string | undefined };

/** The name the frame gives a connection among the plugin's: its own name, else `<name> · <description>` when another connection has the same one. */
export function connectionName(connection: Nameable, list: readonly Nameable[]): string {
  const name = text(connection.name) || UNNAMED;
  const same = list.filter((other) => (text(other.name) || UNNAMED) === name);
  const description = text(connection.description);
  return same.length < 2 || description === '' ? name : `${name}${WHERE_SEPARATOR}${description}`;
}

/** A route that names no connection reads the first one, if any; an explicit route reads only the connection it names, and never another one in its place. */
export function useChosenConnection(plugin: string, route: string | undefined): PageConnection {
  const { connections } = useConnections({ plugin });
  const list = connections.data ?? [];
  const chosen = route === undefined ? list[0] : list.find((candidate) => candidate.id === route);
  return { chosen, pending: connections.isPending, named: chosen === undefined ? undefined : connectionName(chosen, list) };
}

/** What a page says when the plugin has no connection: none is configured, or its files could not be read. The host does not tell a page which, and why is on the Clusters page. */
export const NO_CLUSTER_TITLE = 'No cluster is loaded';
export const NO_CLUSTER_TEXT = 'No cluster is loaded. The Clusters page, the first entry of the sidebar, says why.';

/** What a page says when its route names a connection the plugin does not have. The plugin's list is empty also when it could not be read. */
export const CLUSTER_GONE_TEXT = 'This cluster is not in the config files any more, or they could not be read. The Clusters page, the first entry of the sidebar, says why.';

/** The scope lane's Connection face, declared from the first render so that nothing moves when the connection is known. */
export function connectionFace({ named, pending }: Pick<PageConnection, 'named' | 'pending'>): ShellScopeFace {
  return { label: 'Connection', icon: 'server', text: named ?? (pending ? 'Loading…' : 'None'), role: 'connection' };
}

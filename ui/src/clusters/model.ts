import type { ConnectionV1 } from '@omniviewdev/runtime/ui/pages/v1';

// The Clusters page's connections as plain data: each connection with what its labels say of the cluster, what a person can search it by, how many are connected (the strip's counts) and the ones a search and a
// filter leave. Framework-free.

/** What the card reads of the labels the backend puts on a connection: the API URL and whether the server's certificate is verified. */
export type ClusterLabels = {
  readonly url: string | undefined;
  /** TLS verification is turned off for this connection (`insecure_skip_verify`). */
  readonly insecure: boolean;
};

export type ConnectionRow = {
  readonly connection: ConnectionV1;
  readonly cluster: ClusterLabels;
  /** Everything a person can read on the card, in lower case. */
  readonly search: string;
};

/** Connected; started and refused or lost (needs sign-in, access denied, certificate, not responding, failed); or neither (disconnected, connecting). */
export type Standing = 'connected' | 'attention' | 'disconnected';

const ATTENTION: ReadonlySet<ConnectionV1['state']> = new Set(['unauthorized', 'forbidden', 'certificate', 'unreachable', 'failed']);

const text = (value: string | undefined): string | undefined => (value === undefined || value.trim() === '' ? undefined : value.trim());

/** The facts of a cluster from the labels of its connection; a label the backend does not set is not a fact. */
export function clusterOf(labels: Readonly<Record<string, string>>): ClusterLabels {
  return { url: text(labels.url), insecure: labels.tls_verify === 'false' };
}

/** The rows of the host's connections, in the host's order (by name). */
export function rowsOf(connections: readonly ConnectionV1[]): readonly ConnectionRow[] {
  return connections.map((connection) => {
    const cluster = clusterOf(connection.labels);
    const words = [connection.name, connection.description, cluster.url];
    return { connection, cluster, search: words.filter((word): word is string => word !== undefined).join('\n').toLowerCase() };
  });
}

export const standingOf = ({ connection }: ConnectionRow): Standing => (connection.state === 'connected' ? 'connected' : ATTENTION.has(connection.state) ? 'attention' : 'disconnected');

/** How many connections are in each standing, in the order of the strip; a standing nobody is in is not listed. */
export function standingCounts(rows: readonly ConnectionRow[]): ReadonlyArray<readonly [Standing, number]> {
  return (['connected', 'attention', 'disconnected'] as const).flatMap((standing) => {
    const count = rows.filter((row) => standingOf(row) === standing).length;
    return count === 0 ? [] : [[standing, count] as const];
  });
}

/** The rows a search (a substring of what the card says) and a standing leave. */
export function narrowed(rows: readonly ConnectionRow[], standing: Standing | null, query: string): readonly ConnectionRow[] {
  const terms = query.trim().toLowerCase();
  return rows.filter((row) => (standing === null || standingOf(row) === standing) && (terms === '' || row.search.includes(terms)));
}

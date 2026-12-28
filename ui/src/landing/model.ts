import type { ConnectionV1 } from '@omniviewdev/runtime/ui/pages/v1';

// The landing's connections as plain data: each connection with what its labels say of the cluster, what a person can search it by, how many are connected (the strip's counts) and the ones a search and a
// filter leave. Framework-free.

/** What the backend puts on a connection as labels: the API URL, the token's id and whether the server's certificate is verified. */
export type ClusterLabels = {
  readonly url: string | undefined;
  readonly tokenId: string | undefined;
  /** TLS verification is turned off for this connection (`insecure_skip_verify`). */
  readonly insecure: boolean;
};

export type ConnectionRow = {
  readonly connection: ConnectionV1;
  readonly cluster: ClusterLabels;
  /** Everything a person can read on the card, in lower case. */
  readonly search: string;
};

export type Standing = 'connected' | 'disconnected';

const text = (value: string | undefined): string | undefined => (value === undefined || value.trim() === '' ? undefined : value.trim());

/** The facts of a cluster from the labels of its connection; a label the backend does not set is not a fact. */
export function clusterOf(labels: Readonly<Record<string, string>>): ClusterLabels {
  return { url: text(labels.url), tokenId: text(labels.token_id), insecure: labels.tls_verify === 'false' };
}

/** The rows of the host's connections, in the host's order (by name). */
export function rowsOf(connections: readonly ConnectionV1[]): readonly ConnectionRow[] {
  return connections.map((connection) => {
    const cluster = clusterOf(connection.labels);
    const words = [connection.name, connection.description, cluster.url, cluster.tokenId];
    return { connection, cluster, search: words.filter((word): word is string => word !== undefined).join('\n').toLowerCase() };
  });
}

export const standingOf = ({ connection }: ConnectionRow): Standing => (connection.state === 'connected' ? 'connected' : 'disconnected');

/** How many connections are connected and how many are not, in the order of the strip; a standing nobody is in is not listed. */
export function standingCounts(rows: readonly ConnectionRow[]): ReadonlyArray<readonly [Standing, number]> {
  return (['connected', 'disconnected'] as const).flatMap((standing) => {
    const count = rows.filter((row) => standingOf(row) === standing).length;
    return count === 0 ? [] : [[standing, count] as const];
  });
}

/** The rows a search (a substring of what the card says) and a standing leave. */
export function narrowed(rows: readonly ConnectionRow[], standing: Standing | null, query: string): readonly ConnectionRow[] {
  const terms = query.trim().toLowerCase();
  return rows.filter((row) => (standing === null || standingOf(row) === standing) && (terms === '' || row.search.includes(terms)));
}

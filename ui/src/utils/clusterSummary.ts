import type { ProxmoxObject } from './format';

export type Count = { up: number; total: number };

export type Capacity = { used: number; total: number };

export type ClusterSummary = {
  /** Nodes with `status == online` out of all nodes. */
  nodes: Count;
  /** Running QEMU guests out of all non-template QEMU guests. */
  virtualMachines: Count;
  /** Running LXC guests out of all non-template LXC guests. */
  containers: Count;
  /** Busy and total CPU cores of online nodes; undefined without online nodes, or when one of them is listed without its figures (a token without Sys.Audit on it). */
  cores?: Capacity;
  /** Used and total memory of online nodes, in bytes; undefined as `cores` is. */
  memoryBytes?: Capacity;
  /** Share of online nodes' CPUs in use, 0–1; undefined as `cores` is. */
  cpu?: number;
  /** Share of online nodes' memory in use, 0–1; undefined as `memoryBytes` is. */
  memory?: number;
};

/** A finite number field, or 0. */
export function num(value: unknown): number {
  return typeof value === 'number' && Number.isFinite(value) ? value : 0;
}

/** Templates cannot run, so counting them would make a healthy cluster look partly stopped. */
export function isTemplate(guest: ProxmoxObject): boolean {
  return num(guest.template) === 1;
}

function countGuests(guests: ProxmoxObject[]): Count {
  const real = guests.filter((g) => !isTemplate(g));
  return { up: real.filter((g) => g.status === 'running').length, total: real.length };
}

/**
 * Cluster-wide health from `/cluster/resources` entries. Node `cpu` is the
 * busy fraction of that node's `maxcpu`, so cluster CPU is weighted by core count.
 */
export function summarizeCluster(
  nodes: ProxmoxObject[],
  virtualMachines: ProxmoxObject[],
  containers: ProxmoxObject[],
): ClusterSummary {
  const online = nodes.filter((n) => n.status === 'online');
  // A sum of the nodes whose figures are listed is no figure of the cluster.
  const told = (field: string) => online.length > 0 && online.every((n) => typeof n[field] === 'number' && Number.isFinite(n[field]));
  const cores = told('maxcpu') ? { used: online.reduce((sum, n) => sum + num(n.cpu) * num(n.maxcpu), 0), total: online.reduce((sum, n) => sum + num(n.maxcpu), 0) } : undefined;
  const memoryBytes = told('maxmem') ? { used: online.reduce((sum, n) => sum + num(n.mem), 0), total: online.reduce((sum, n) => sum + num(n.maxmem), 0) } : undefined;

  return {
    nodes: { up: online.length, total: nodes.length },
    virtualMachines: countGuests(virtualMachines),
    containers: countGuests(containers),
    ...(cores === undefined ? {} : { cores }),
    ...(memoryBytes === undefined ? {} : { memoryBytes }),
    ...(cores !== undefined && cores.total > 0 ? { cpu: cores.used / cores.total } : {}),
    ...(memoryBytes !== undefined && memoryBytes.total > 0 ? { memory: memoryBytes.used / memoryBytes.total } : {}),
  };
}

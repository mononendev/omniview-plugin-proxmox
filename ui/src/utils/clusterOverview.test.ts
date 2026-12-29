import { describe, expect, it } from 'vitest';

import { analyzeCluster } from './clusterOverview';
import { summarizeCluster } from './clusterSummary';
import { CONTAINERS, NODES, STORAGE, VMS } from './fixtures';

describe('summarizeCluster', () => {
  it('counts only the guests that can run, and weights CPU by cores of the online nodes', () => {
    const summary = summarizeCluster(NODES, VMS, CONTAINERS);
    expect(summary.nodes).toEqual({ up: 1, total: 2 });
    // The template is no guest: one of three VMs runs, and the container runs.
    expect(summary.virtualMachines).toEqual({ up: 1, total: 3 });
    expect(summary.containers).toEqual({ up: 1, total: 1 });
    expect(summary.cpu).toBeCloseTo(0.25);
    expect(summary.memory).toBeCloseTo(0.25);
  });

  it('says nothing of usage when no node is online', () => {
    const summary = summarizeCluster([NODES[1]!], [], []);
    expect(summary.cpu).toBeUndefined();
    expect(summary.memory).toBeUndefined();
  });
});

describe('analyzeCluster', () => {
  const overview = analyzeCluster(NODES, STORAGE, VMS, CONTAINERS);

  it('breaks guests down by state and leaves templates out of them', () => {
    expect(overview.virtualMachines).toEqual({ running: 1, stopped: 1, other: 1, templates: 1 });
    expect(overview.allocated).toEqual({ vcpus: 6, memory: 5 * 2 ** 30 });
  });

  it('counts shared storage once, preferring an available entry, and sums only available storage', () => {
    expect(overview.storageEntries.map((entry) => entry.label)).toEqual(['ceph', 'local on pve1']);
    expect(overview.storage).toEqual({ used: 100 * 2 ** 30, total: 200 * 2 ** 30 });
  });

  it('lists the busiest running guests, by cores and by memory', () => {
    expect(overview.topCpu.map((guest) => guest.name)).toEqual(['web (100)', 'cache (200)']);
    expect(overview.topMemory.map((guest) => guest.name)).toEqual(['web (100)', 'cache (200)']);
  });
});

// What Proxmox VE 9.3 lists to a token with VM.Audit on one guest only: the node without its figures (it gives them only with Sys.Audit on
// /nodes/<node>), no storage (Datastore.Audit), and the guest.
const AUDIT_NODE = { id: 'node/pve-sandbox', type: 'node', status: 'online', level: '', hastate: 'online', node: 'pve-sandbox', 'cgroup-mode': 2 };
const AUDIT_VM = { status: 'running', maxcpu: 1, node: 'pve-sandbox', cpu: 0.85, name: 'pxc-vm-b', vmid: 291, id: 'qemu/291', type: 'qemu', maxmem: 67108864, mem: 29544448, template: 0, uptime: 231 };

describe('a token that may not read every figure', () => {
  const overview = analyzeCluster([AUDIT_NODE], [], [AUDIT_VM], []);

  it('has no cores, memory, storage or uptime, rather than zeros', () => {
    expect(overview.summary.cores).toBeUndefined();
    expect(overview.summary.memoryBytes).toBeUndefined();
    expect(overview.storage).toBeUndefined();
    expect(overview.nodes[0]?.uptime).toBeUndefined();
    expect(overview.summary.nodes).toEqual({ up: 1, total: 1 });
  });

  it('does not sum the nodes it sees into a total of the cluster', () => {
    const summary = summarizeCluster([NODES[0]!, { ...AUDIT_NODE, id: 'node/pve3', node: 'pve3' }], [], []);
    expect(summary.cores).toBeUndefined();
    expect(summary.cpu).toBeUndefined();
    expect(summary.memory).toBeUndefined();
  });

  it('names the rights it lacks', () => {
    expect(overview.rightsMissing).toEqual(['Sys.Audit on /nodes/pve-sandbox', 'Datastore.Audit on /storage']);
    expect(analyzeCluster(NODES, STORAGE, VMS, CONTAINERS).rightsMissing).toEqual([]);
  });
});

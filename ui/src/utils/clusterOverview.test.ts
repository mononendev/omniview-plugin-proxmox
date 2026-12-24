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

  it('raises what needs attention: an offline node, storage over 85 %, a guest that is neither running nor stopped', () => {
    expect(overview.issues.map((issue) => issue.message)).toEqual(['1 node offline: pve2', 'ceph is 90 % full', '1 guest neither running nor stopped: old (102) is paused']);
    expect(overview.issues.map((issue) => issue.severity)).toEqual(['danger', 'warning', 'warning']);
  });

  it('lists the busiest running guests, by cores and by memory', () => {
    expect(overview.topCpu.map((guest) => guest.name)).toEqual(['web (100)', 'cache (200)']);
    expect(overview.topMemory.map((guest) => guest.name)).toEqual(['web (100)', 'cache (200)']);
  });
});

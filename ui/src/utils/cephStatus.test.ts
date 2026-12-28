import { describe, expect, it } from 'vitest';

import { monitorCount, summarizeCephStatus } from './cephStatus';
import { CEPH_STATUS } from './fixtures';

describe('summarizeCephStatus', () => {
  const summary = summarizeCephStatus(CEPH_STATUS);

  it('orders health checks errors first and muted last, with their detail lines', () => {
    expect(summary.health.status).toBe('HEALTH_WARN');
    expect(summary.health.checks.map((check) => [check.code, check.muted])).toEqual([['MON_DISK_LOW', false], ['OSD_DOWN', false], ['RECENT_CRASH', true]]);
    expect(summary.health.checks[1]?.details).toEqual(['osd.2 (root=default,host=pve2) is down']);
  });

  it('reads capacity, monitors, managers, OSDs and metadata servers', () => {
    expect(summary.capacity).toMatchObject({ used: 30 * 2 ** 30, total: 100 * 2 ** 30, available: 70 * 2 ** 30, objects: 2500 });
    expect(summary.monitors).toEqual({ total: 3, inQuorum: ['pve1', 'pve2'], outOfQuorum: ['pve3'], quorumAgeSeconds: 7200 });
    expect(summary.managers).toEqual({ active: 'pve1', available: true, standbys: ['pve2'], standbyCount: 1 });
    expect(summary.osds).toEqual({ total: 3, up: 2, in: 3 });
    expect(summary.mds).toEqual({ ranks: [{ name: 'mds.a', state: 'up:active' }], standbyCount: 1 });
    expect(summary.services).toEqual([{ name: 'rgw', count: 1 }]);
  });

  it('reads placement groups by state, largest first, with the degraded share and the I/O', () => {
    expect(summary.pgs?.byState.map((state) => state.state)).toEqual(['active+clean', 'active+undersized+degraded']);
    expect(summary.pgs).toMatchObject({ total: 97, pools: 3, degraded: 0.02 });
    expect(summary.io).toMatchObject({ readBytes: 1024, writeBytes: 2048, readOps: 3, writeOps: 4 });
    expect(summary.progress).toEqual([{ message: 'Rebalancing', fraction: 0.4 }]);
  });

  it('leaves out what a partial answer does not say', () => {
    const partial = summarizeCephStatus({ fsid: 'x' });
    expect(partial).toMatchObject({ fsid: 'x', services: [], progress: [] });
    expect(partial.capacity).toBeUndefined();
    expect(partial.osds).toBeUndefined();
    expect(monitorCount({})).toBeUndefined();
  });
});

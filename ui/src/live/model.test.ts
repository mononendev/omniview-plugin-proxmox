import { describe, expect, it } from 'vitest';

import { appendSample, EMPTY_HISTORY, HISTORY_POINTS, liveOf, type GuestLive, type NodeLive } from './model';

const node = (time: string, instance = 'a', used = 0.25) =>
  liveOf(
    {
      available: true,
      instance,
      time,
      cpu: { used, ioWait: 0.01, logicalCPUs: 6 },
      memory: { totalBytes: 100, availableBytes: 40, availableWithZfsCacheBytes: 70, zfsCache: { sizeBytes: 30, reclaimableBytes: 30, hitRatio: 0.9 } },
      pressure: { cpuSome: 0.02, avg10: { cpuSome: 0.01 } },
      disks: [{ name: 'sda', readBytesPerSecond: 1024, readLatencySeconds: 0.002 }],
      network: [{ name: 'eno1', up: true, rxErrors: 1, txErrors: 0, crcErrors: 2, rxDrops: 3 }],
      sensors: [{ chip: 'coretemp', label: 'Core 0', kind: 'temperature', value: 51, alarm: false }, { chip: 'x', kind: 'fan' }],
      clock: { synchronized: true, maxErrorSeconds: 0.04 },
      unavailable: { 'zfs.arc': 'no zfs module' },
    },
    'node',
  ) as NodeLive;

describe('live answers', () => {
  it('reads a node, with the ZFS cache apart and errors of the interval summed', () => {
    const n = node('2026-12-27T17:00:00Z');
    expect(n.kind).toBe('node');
    expect(n.memory).toMatchObject({ zfsCacheBytes: 30, zfsReclaimableBytes: 30, availableWithZfsCacheBytes: 70 });
    expect(n.network[0]).toMatchObject({ errors: 3, drops: 3 });
    expect(n.sensors).toHaveLength(1);
    expect(n.unavailable).toEqual(['zfs.arc: no zfs module']);
  });

  it('keeps a missing value missing, never zero', () => {
    const n = liveOf({ available: true, instance: 'a', time: '2026-12-27T17:00:00Z', cpu: {}, memory: {}, disks: [{ name: 'sdb' }], network: [{ name: 'eth0', up: false }] }, 'node') as NodeLive;
    expect(n.cpu.used).toBeUndefined();
    expect(n.disks[0]?.readBytesPerSecond).toBeUndefined();
    expect(n.network[0]?.errors).toBeUndefined();
  });

  it('reads a guest that does not run, and a limit that is none', () => {
    const stopped = liveOf({ available: true, instance: 'a', time: '2026-12-27T17:00:00Z', running: false, node: 'pve1' }, 'guest') as GuestLive;
    expect(stopped.running).toBe(false);
    const running = liveOf({ available: true, instance: 'a', time: '2026-12-27T17:00:00Z', running: true, memory: { currentBytes: 5, maxBytes: 'unlimited' }, io: { available: false } }, 'guest') as GuestLive;
    expect(running.memory.maxBytes).toBe('unlimited');
    expect(running.ioAvailable).toBe(false);
  });

  it('says why there are no values', () => {
    const answer = liveOf({ available: false, broker: { state: 'failed', retryAt: '2026-12-27T18:00:05Z' }, failure: { title: 'Broker did not start', message: 'm', suggestion: 's' } }, 'node');
    expect(answer).toMatchObject({
      kind: 'none',
      brokerState: 'failed',
      failure: { title: 'Broker did not start', message: 'm', suggestion: 's' },
      needsRetry: false,
      retryAt: '2026-12-27T18:00:05Z',
    });
  });
});

describe('the live history', () => {
  it('keeps each sample once, in time order, and only the newest', () => {
    let history = EMPTY_HISTORY;
    for (let i = 0; i < HISTORY_POINTS + 5; i += 1) history = appendSample(history, node(new Date(Date.UTC(2026, 11, 27, 17, 0, i * 2)).toISOString()));
    history = appendSample(history, node(new Date(Date.UTC(2026, 11, 27, 17, 0, (HISTORY_POINTS + 4) * 2)).toISOString()));
    expect(history.points).toHaveLength(HISTORY_POINTS);
    expect(history.points.at(-1)?.values.memoryUsedWithoutZfsCache).toBe(30);
  });

  it('starts again with a new broker run: no line crosses a restart', () => {
    let history = appendSample(EMPTY_HISTORY, node('2026-12-27T17:00:00Z', 'a'));
    history = appendSample(history, node('2026-12-27T17:00:02Z', 'a'));
    history = appendSample(history, node('2026-12-27T17:00:04Z', 'b'));
    expect(history).toMatchObject({ instance: 'b' });
    expect(history.points).toHaveLength(1);
  });
});

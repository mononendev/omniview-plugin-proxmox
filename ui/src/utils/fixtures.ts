import type { ProxmoxObject } from './format';

// `/cluster/resources` entries and a `ceph status`, as Proxmox answers them, for the tests of the pure logic.

const entry = (fields: Record<string, unknown>): ProxmoxObject => fields as ProxmoxObject;

export const NODES = [
  entry({ id: 'node/pve1', node: 'pve1', status: 'online', cpu: 0.25, maxcpu: 8, mem: 8 * 2 ** 30, maxmem: 32 * 2 ** 30, uptime: 90000 }),
  entry({ id: 'node/pve2', node: 'pve2', status: 'offline', maxcpu: 8, maxmem: 32 * 2 ** 30 }),
];

export const STORAGE = [
  entry({ id: 'storage/pve1/local', storage: 'local', node: 'pve1', plugintype: 'dir', status: 'available', disk: 10 * 2 ** 30, maxdisk: 100 * 2 ** 30 }),
  entry({ id: 'storage/pve1/ceph', storage: 'ceph', node: 'pve1', plugintype: 'rbd', shared: 1, status: 'available', disk: 90 * 2 ** 30, maxdisk: 100 * 2 ** 30 }),
  entry({ id: 'storage/pve2/ceph', storage: 'ceph', node: 'pve2', plugintype: 'rbd', shared: 1, status: 'unknown', disk: 0, maxdisk: 0 }),
];

export const VMS = [
  entry({ id: 'qemu/100', vmid: 100, name: 'web', node: 'pve1', status: 'running', cpu: 0.5, maxcpu: 4, mem: 2 * 2 ** 30, maxmem: 4 * 2 ** 30 }),
  entry({ id: 'qemu/101', vmid: 101, name: 'db', node: 'pve1', status: 'stopped', maxcpu: 2, maxmem: 2 ** 31 }),
  entry({ id: 'qemu/102', vmid: 102, name: 'old', node: 'pve1', status: 'paused', maxcpu: 1, maxmem: 2 ** 30 }),
  entry({ id: 'qemu/900', vmid: 900, name: 'template', node: 'pve1', status: 'stopped', template: 1 }),
];

export const CONTAINERS = [entry({ id: 'lxc/200', vmid: 200, name: 'cache', node: 'pve1', status: 'running', cpu: 0.1, maxcpu: 2, mem: 2 ** 29, maxmem: 2 ** 30 })];

/** `ceph status` as Proxmox answers it: health with a check, three monitors with one out of quorum, OSDs, a manager and PGs not all clean. */
export const CEPH_STATUS = {
  fsid: 'a7f64266-0894-4f1e-a635-d0aeaca0e993',
  health: {
    status: 'HEALTH_WARN',
    checks: {
      OSD_DOWN: { severity: 'HEALTH_WARN', summary: { message: '1 osds down' }, detail: [{ message: 'osd.2 (root=default,host=pve2) is down' }], muted: false },
      MON_DISK_LOW: { severity: 'HEALTH_ERR', summary: { message: 'mon pve3 is low on available space' }, muted: false },
      RECENT_CRASH: { severity: 'HEALTH_WARN', summary: { message: '1 daemons have recently crashed' }, muted: true },
    },
  },
  quorum_names: ['pve1', 'pve2'],
  quorum_age: 7200,
  monmap: { min_mon_release_name: 'reef', mons: [{ name: 'pve1' }, { name: 'pve2' }, { name: 'pve3' }] },
  osdmap: { num_osds: 3, num_up_osds: 2, num_in_osds: 3 },
  mgrmap: { available: true, active_name: 'pve1', num_standbys: 1, standbys: [{ name: 'pve2' }] },
  fsmap: { by_rank: [{ name: 'mds.a', status: 'up:active' }], 'up:standby': 1 },
  servicemap: { services: { rgw: { daemons: { summary: '', 'rgw.1': {} } } } },
  pgmap: {
    num_pgs: 97,
    num_pools: 3,
    bytes_used: 30 * 2 ** 30,
    bytes_total: 100 * 2 ** 30,
    bytes_avail: 70 * 2 ** 30,
    data_bytes: 10 * 2 ** 30,
    num_objects: 2500,
    degraded_ratio: 0.02,
    pgs_by_state: [
      { state_name: 'active+undersized+degraded', count: 12 },
      { state_name: 'active+clean', count: 85 },
    ],
    read_bytes_sec: 1024,
    write_bytes_sec: 2048,
    read_op_per_sec: 3,
    write_op_per_sec: 4,
  },
  progress_events: { a: { message: 'Rebalancing', progress: 0.4 } },
};

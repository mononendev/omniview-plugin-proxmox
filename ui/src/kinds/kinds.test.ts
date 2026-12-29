import { admitCell } from '@omniviewdev/runtime/ui/testing';
import { describe, expect, it } from 'vitest';

import { RESOURCE_KEYS } from '../constants';
import { CEPH_STATUS } from '../utils/fixtures';
import { relatedSections } from './related';
import { KINDS, kindOf } from './index';
import { cephOverview } from './cephSections';
import { summarySection } from './sections';
import { entryOf } from './testing';

// What each type's table draws, as the kit's cells: the golden of a row of each type, and the check that the host admits every cell of every column.

const GIB = 2 ** 30;

/** A column's cell of a row, by the column's id. */
function cells(type: string, entry: ReturnType<typeof entryOf>): Record<string, unknown> {
  const kind = kindOf(type)!;
  return Object.fromEntries(kind.columns.map((column) => [column.id, column.cell(entry)]));
}

describe('the cells of a table', () => {
  it('draw a running guest: byte counts as quantities, usage as a ratio with zones, its storage as tags', () => {
    const vm = entryOf(RESOURCE_KEYS.virtualMachine, 'qemu/100', {
      vmid: 100, name: 'web', node: 'pve1', status: 'running', maxcpu: 4, cpu: 0.5, mem: 2 * GIB, maxmem: 4 * GIB, maxdisk: 32 * GIB, tags: 'prod;web',
      omniview: { node: 'node/pve1', storage: ['storage/pve1/local', 'storage/pve2/ceph'] },
    });
    expect(cells(RESOURCE_KEYS.virtualMachine, vm)).toEqual({
      name: { kind: 'text', text: 'web' },
      vmid: { kind: 'text', text: '100', mono: true },
      node: { kind: 'text', text: 'pve1' },
      status: { kind: 'status', label: 'running', role: 'running' },
      maxcpu: { kind: 'number', value: 4 },
      cpu: { kind: 'ratio', value: 0.5, label: 'CPU', thresholds: [{ at: 0.6, tone: 'warning' }, { at: 0.85, tone: 'error' }] },
      mem: { kind: 'quantity', value: 2 * GIB, unit: 'bytes' },
      maxmem: { kind: 'quantity', value: 4 * GIB, unit: 'bytes' },
      maxdisk: { kind: 'quantity', value: 32 * GIB, unit: 'bytes' },
      storage: { kind: 'tags', items: [{ text: 'local', icon: 'hard-drive' }, { text: 'ceph (pve2)', icon: 'hard-drive' }] },
      tags: { kind: 'tags', items: [{ text: 'prod' }, { text: 'web' }] },
    });
  });

  it('call a template a template, and draw a value Proxmox did not send as the dash', () => {
    const template = entryOf(RESOURCE_KEYS.virtualMachine, 'qemu/900', { vmid: 900, name: 'base', node: 'pve1', status: 'stopped', template: 1 });
    expect(cells(RESOURCE_KEYS.virtualMachine, template)).toMatchObject({ status: { kind: 'status', label: 'template', role: 'info' }, cpu: { kind: 'none' }, mem: { kind: 'none' }, tags: { kind: 'none' } });
  });

  it('draw a node and its storage', () => {
    const node = entryOf(RESOURCE_KEYS.node, 'node/pve2', { node: 'pve2', status: 'offline', maxcpu: 8 });
    expect(cells(RESOURCE_KEYS.node, node)).toMatchObject({ node: { kind: 'text', text: 'pve2' }, status: { kind: 'status', label: 'offline', role: 'error' }, maxcpu: { kind: 'number', value: 8 }, cpu: { kind: 'none' } });
    const storage = entryOf(RESOURCE_KEYS.storage, 'storage/pve1/local', { storage: 'local', node: 'pve1', status: 'available', plugintype: 'dir', disk: 90 * GIB, maxdisk: 100 * GIB });
    expect(cells(RESOURCE_KEYS.storage, storage)).toMatchObject({ status: { role: 'healthy' }, disk: { kind: 'quantity', unit: 'bytes' }, usage: { kind: 'ratio', value: 0.9 } });
  });

  it('draw a Ceph OSD and the cluster', () => {
    const osd = entryOf(RESOURCE_KEYS.cephOSD, 'osd.2', { name: 'osd.2', host: 'pve2', status: 'down', in: 1, device_class: 'ssd', bytes_used: GIB, total_space: 10 * GIB });
    expect(cells(RESOURCE_KEYS.cephOSD, osd)).toMatchObject({ status: { kind: 'status', label: 'down', role: 'error' }, in: { kind: 'bool', value: true }, used: { kind: 'quantity', value: GIB } });
    const cluster = entryOf(RESOURCE_KEYS.cephCluster, CEPH_STATUS.fsid, CEPH_STATUS);
    expect(cells(RESOURCE_KEYS.cephCluster, cluster)).toMatchObject({ health: { kind: 'status', label: 'HEALTH_WARN', role: 'attention' }, monitors: { kind: 'number', value: 3 }, osds: { kind: 'number', value: 3 }, pgs: { value: 97 } });
  });

  it('draw a task by what it came to, and a snapshot with a link to its guest', () => {
    const running = entryOf(RESOURCE_KEYS.task, 'UPID:pve1:1', { upid: 'UPID:pve1:1', node: 'pve1', type: 'qmstart', user: 'root@pam', starttime: 1_700_000_000 });
    const failed = entryOf(RESOURCE_KEYS.task, 'UPID:pve1:2', { upid: 'UPID:pve1:2', node: 'pve1', type: 'qmstop', status: 'command failed', starttime: 1_700_000_000, endtime: 1_700_000_005 });
    expect(cells(RESOURCE_KEYS.task, running)).toMatchObject({ status: { label: 'Running', role: 'running' }, starttime: { kind: 'time', at: 1_700_000_000_000 }, endtime: { kind: 'none' } });
    expect(cells(RESOURCE_KEYS.task, failed)).toMatchObject({ status: { label: 'Failed', role: 'error', tip: 'command failed' }, endtime: { kind: 'time', at: 1_700_000_005_000 } });
    const snapshot = entryOf(RESOURCE_KEYS.snapshot, 'lxc/200/before', { name: 'before', description: 'before the upgrade', snaptime: 1_700_000_000, vmstate: 0 });
    expect(cells(RESOURCE_KEYS.snapshot, snapshot)).toMatchObject({ guest: { kind: 'ref', text: 'lxc/200', to: { page: 'container', params: { id: 'lxc/200' } } }, vmstate: { kind: 'bool', value: false } });
  });

  it('are cells the host admits, in every column of every type', () => {
    const rows: Record<string, Record<string, unknown>> = {
      [RESOURCE_KEYS.node]: { node: 'pve1', status: 'online', maxcpu: 8, cpu: 0.1, mem: GIB, maxmem: 2 * GIB, maxdisk: GIB },
      [RESOURCE_KEYS.virtualMachine]: { vmid: 1, name: 'a', node: 'pve1', status: 'paused', cpu: 0.9, maxcpu: 2, tags: 'x y' },
      [RESOURCE_KEYS.task]: { upid: 'UPID:pve1:1', node: 'pve1', status: 'OK', starttime: 1, endtime: 2 },
      [RESOURCE_KEYS.cephCluster]: CEPH_STATUS,
    };
    for (const kind of KINDS) {
      const entry = entryOf(kind.type, `${kind.page}/1`, rows[kind.type] ?? { name: 'x', status: 'up', state: 'up:active', storage: 's', node: 'n' });
      for (const column of kind.columns) {
        const cell = column.cell(entry);
        // A cell the host refuses comes back as the code of its first fault, a string; one it admits comes back as it is.
        expect(admitCell(cell), `${kind.page}.${column.id}`).toEqual(cell);
      }
    }
  });

  it('sort by the value a column compares by, numbers as numbers', () => {
    const column = kindOf(RESOURCE_KEYS.virtualMachine)!.columns.find((candidate) => candidate.id === 'vmid')!;
    expect(column.sort).toBe('number');
    expect(column.sortValue?.(entryOf(RESOURCE_KEYS.virtualMachine, 'qemu/9', { vmid: 9 }))).toBe(9);
    expect(column.sortValue?.(entryOf(RESOURCE_KEYS.virtualMachine, 'qemu/x', {}))).toBeUndefined();
  });
});

describe('the Related tab', () => {
  it('lists what an object runs on and uses, and what runs on it', () => {
    const resource = (type: string, id: string) => ({ resource: { reference: { address: { type, id } } }, depth: 0, state: 'present', unresolved: false }) as never;
    const graph = {
      nodes: [resource(RESOURCE_KEYS.virtualMachine, 'qemu/100'), resource(RESOURCE_KEYS.node, 'node/pve1'), resource(RESOURCE_KEYS.storage, 'storage/pve1/local'), resource(RESOURCE_KEYS.container, 'lxc/9')],
      edges: [
        { source: 0, target: 1, type: 'runs_on' },
        { source: 0, target: 2, type: 'uses' },
        { source: 3, target: 0, type: 'uses' },
        { source: 1, target: 2, type: 'runs_on' },
      ],
    } as never;
    const sections = relatedSections(graph);
    expect(sections.map((section) => section.title)).toEqual(['Runs on', 'Uses', 'Used by']);
    expect(sections[0]).toMatchObject({ kind: 'list', count: 1, rows: [{ title: { kind: 'ref', text: 'node/pve1', to: { page: 'node', params: { id: 'node/pve1' } } }, detail: 'Node' }] });
  });
});

describe('the Overview of a Ceph cluster', () => {
  it('has its health, capacity, services, placement groups, I/O and progress', () => {
    const sections = cephOverview(entryOf(RESOURCE_KEYS.cephCluster, CEPH_STATUS.fsid, CEPH_STATUS));
    expect(sections.map((section) => section.id)).toEqual(['health', 'capacity-bar', 'capacity', 'services', 'pgs', 'pg-objects', 'io', 'progress', 'cluster']);
    expect(sections[0]).toMatchObject({ kind: 'list', count: 3 });
  });
});

describe('the Summary of a task', () => {
  it('names the error of a task that failed, and nothing for one that ended well', () => {
    const task = kindOf(RESOURCE_KEYS.task)!;
    const failed = entryOf(RESOURCE_KEYS.task, 'UPID:pve1:2', {
      upid: 'UPID:pve1:2', node: 'pve1', type: 'qmstart', status: 'stopped', exitstatus: "volume 'local:iso/pxc-missing.iso' does not exist", starttime: 1_700_000_000, endtime: 1_700_000_001,
    });
    const rows = summarySection(task, failed).rows;
    expect(rows.find((row) => row.id === 'status')?.cell).toMatchObject({ kind: 'status', label: 'Failed' });
    expect(rows.find((row) => row.id === 'error')).toMatchObject({ label: 'Error', cell: { kind: 'text', text: "volume 'local:iso/pxc-missing.iso' does not exist" } });
    const ok = entryOf(RESOURCE_KEYS.task, 'UPID:pve1:3', { upid: 'UPID:pve1:3', node: 'pve1', type: 'qmstart', status: 'stopped', exitstatus: 'OK', starttime: 1, endtime: 2 });
    expect(summarySection(task, ok).rows.some((row) => row.id === 'error')).toBe(false);
  });
});

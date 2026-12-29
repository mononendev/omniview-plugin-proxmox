import { describe, expect, it } from 'vitest';

import { RESOURCE_KEYS } from '../constants';

import { ratioCell } from './cells';
import { deleteCommandOf, listDeletes } from './delete';
import { kindOf } from './index';
import { entryOf } from './testing';

const vm = (status: string) => entryOf(RESOURCE_KEYS.virtualMachine, 'qemu/300', { node: 'pve1', vmid: 300, status });
const ct = (status: string) => entryOf(RESOURCE_KEYS.container, 'lxc/293', { node: 'pve1', vmid: 293, status });

describe('Delete of a guest', () => {
  // Omniview 0.37 has no reason of the plugin for a row it is told not to offer Delete: it says the row is no longer available. The backend refuses a running guest in its own words.
  it('is offered on every row of guests and snapshots, so that a running guest is refused with the true reason', () => {
    expect(listDeletes(kindOf(RESOURCE_KEYS.virtualMachine)!)).toBe(true);
    expect(listDeletes(kindOf(RESOURCE_KEYS.container)!)).toBe(true);
    expect(listDeletes(kindOf(RESOURCE_KEYS.snapshot)!)).toBe(true);
    expect(listDeletes(kindOf(RESOURCE_KEYS.node)!)).toBeUndefined();
  });

  it('is a button of the page, which says to stop a running guest first', () => {
    expect(deleteCommandOf(kindOf(RESOURCE_KEYS.container)!, ct('running'))).toEqual({ disabledReason: 'Stop the container before deleting it.' });
    expect(deleteCommandOf(kindOf(RESOURCE_KEYS.virtualMachine)!, vm('paused'))).toEqual({ disabledReason: 'Stop the virtual machine before deleting it.' });
    const stopped = deleteCommandOf(kindOf(RESOURCE_KEYS.container)!, ct('stopped'));
    expect(stopped?.disabledReason).toBeUndefined();
    expect(stopped?.target?.reference).toEqual(ct('stopped').record.record.reference);
    expect(deleteCommandOf(kindOf(RESOURCE_KEYS.node)!, entryOf(RESOURCE_KEYS.node, 'node/pve1', { node: 'pve1', status: 'online' }))).toBeUndefined();
  });
});

describe('a usage ratio', () => {
  // Proxmox VE answers a negative CPU for the first sample after a container starts again.
  it('has no value below zero', () => {
    expect(ratioCell(-0.012, 'CPU')).toEqual({ kind: 'none' });
    expect(ratioCell(0, 'CPU')).toMatchObject({ kind: 'ratio', value: 0 });
  });
});

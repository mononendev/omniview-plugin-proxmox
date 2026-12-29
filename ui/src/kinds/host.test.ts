import { describe, expect, it, vi } from 'vitest';

import { RESOURCE_KEYS } from '../constants';
import { NO_SSH_SETTINGS } from '../shell';

import { holdWindow, windowOf } from './host';
import { entryOf } from './testing';

describe('what a list holds for its row menus', () => {
  it('is the list of the row’s own type, also when the window keeps the list of another type of the connection mounted', () => {
    const node = entryOf(RESOURCE_KEYS.node, 'node/pve1', { node: 'pve1', status: 'online' });
    const held = (rows: ReturnType<typeof entryOf>[]) => ({ panel: undefined, scope: 'east', shell: NO_SSH_SETTINGS, latest: (id: string) => rows.find((row) => row.id === id), shellFailed: vi.fn() });
    const nodes = holdWindow('east', RESOURCE_KEYS.node, held([node]));
    const vms = holdWindow('east', RESOURCE_KEYS.virtualMachine, held([]));
    expect(windowOf('east', RESOURCE_KEYS.node)?.latest('node/pve1')).toBe(node);
    vms();
    expect(windowOf('east', RESOURCE_KEYS.node)?.latest('node/pve1')).toBe(node);
    nodes();
    expect(windowOf('east', RESOURCE_KEYS.node)).toBeUndefined();
  });
});

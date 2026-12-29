import type { ConnectionV1, ConnectionsHostV1 } from '@omniviewdev/runtime/ui/pages/v1';
import { render, screen } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { RESOURCE_KEYS } from '../constants';
import type { Entry } from '../data/entries';
import type { KindRows } from '../data/useKindRows';
import { useKindRows } from '../data/useKindRows';
import { entryOf } from '../kinds/testing';

import type { ConnectionRow } from './model';
import { Card } from './page';

// The card of a cluster, drawn with the real kit: the kit's ResourceCard throws on more than three figures, and a connected cluster used to give it seven.

vi.mock('../data/useKindRows', () => ({ useKindRows: vi.fn() }));

const rows: Record<string, readonly Entry[]> = {
  [RESOURCE_KEYS.node]: [
    entryOf(RESOURCE_KEYS.node, 'node/pve1', { node: 'pve1', status: 'online', cpu: 0.2, maxcpu: 4, mem: 3 * 1024 ** 3, maxmem: 4 * 1024 ** 3 }),
    entryOf(RESOURCE_KEYS.node, 'node/pve2', { node: 'pve2', status: 'offline' }),
  ],
  [RESOURCE_KEYS.virtualMachine]: [entryOf(RESOURCE_KEYS.virtualMachine, 'qemu/300', { node: 'pve1', vmid: 300, status: 'running' })],
  [RESOURCE_KEYS.container]: [
    entryOf(RESOURCE_KEYS.container, 'lxc/201', { node: 'pve1', vmid: 201, status: 'running' }),
    entryOf(RESOURCE_KEYS.container, 'lxc/202', { node: 'pve1', vmid: 202, status: 'stopped' }),
  ],
};

beforeEach(() => {
  vi.mocked(useKindRows).mockReset();
  vi.mocked(useKindRows).mockImplementation((type, connection) => ({ entries: connection === undefined ? [] : (rows[type] ?? []), complete: connection !== undefined }) as unknown as KindRows);
});

const connections = { open: vi.fn(), connect: vi.fn(), disconnect: vi.fn(), check: vi.fn() } as unknown as ConnectionsHostV1;

function rowOf(state: ConnectionV1['state']): ConnectionRow {
  return {
    connection: { key: 'east', name: 'East', state, role: state === 'connected' ? 'healthy' : 'stopped', word: state === 'connected' ? 'Connected' : 'Disconnected' },
    cluster: { url: 'https://pve1.example:8006', insecure: false },
  } as unknown as ConnectionRow;
}

describe('Card', () => {
  it('draws a connected cluster with nodes, guests and memory, and its API URL', () => {
    render(<Card row={rowOf('connected')} connections={connections} menu="menu" say={vi.fn()} />);
    expect(screen.getByText('1/2 online')).toBeInTheDocument();
    expect(screen.getByText('2/3 running')).toBeInTheDocument();
    expect(screen.getAllByText('75%').length).toBeGreaterThan(0);
    expect(screen.getByText('https://pve1.example:8006')).toBeInTheDocument();
  });

  it('names the API URL of a cluster that is not connected', () => {
    render(<Card row={rowOf('disconnected')} connections={connections} menu="menu" say={vi.fn()} />);
    expect(screen.getByText('https://pve1.example:8006')).toBeInTheDocument();
    expect(screen.queryByText(/online/)).toBeNull();
  });
});

describe('the filter of the connections', () => {
  it('counts a connection that needs sign-in, or failed, apart from one that is only disconnected', async () => {
    const { rowsOf, standingCounts, narrowed } = await import('./model');
    const of = (key: string, state: ConnectionV1['state']) => ({ key, name: key, state, labels: {} }) as unknown as ConnectionV1;
    const rows = rowsOf([of('a', 'connected'), of('b', 'unauthorized'), of('c', 'disconnected'), of('d', 'unreachable'), of('e', 'connecting')]);
    expect(standingCounts(rows)).toEqual([['connected', 1], ['attention', 2], ['disconnected', 2]]);
    expect(narrowed(rows, 'disconnected', '').map((row) => row.connection.key)).toEqual(['c', 'e']);
  });
});

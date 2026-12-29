import type { ContextV1 } from '@omniviewdev/runtime/ui/pages/v1';
import { useConnections } from '@omniviewdev/runtime/ui/v2';
import { renderHook } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { CLUSTER_GONE_TEXT, NO_CONNECTIONS_TEXT } from '../connection/chosen';
import { useKindRows } from '../data/useKindRows';

import { KINDS } from './index';
import { useKindPage } from './list';

// Which cluster a list reads. `useKindRows` starts the connection it is given, so a list that is given another cluster's also connects it.

vi.mock('@omniviewdev/runtime/ui/v2', async (original) => ({ ...(await original<object>()), useConnections: vi.fn() }));
vi.mock('../data/useKindRows', async (original) => ({ ...(await original<object>()), useKindRows: vi.fn() }));

const kind = KINDS[0]!;

function listOf(connection: string | undefined, connections: object) {
  vi.mocked(useConnections).mockReturnValue({ connections } as unknown as ReturnType<typeof useConnections>);
  const context = { plugin: 'proxmox', route: { page: kind.page, connection, params: {} } } as unknown as ContextV1;
  return renderHook(() => useKindPage(kind, context)).result.current;
}

const EAST = { data: [{ id: 'east', name: 'East' }], isPending: false };

beforeEach(() => {
  vi.mocked(useKindRows).mockReset();
  vi.mocked(useKindRows).mockReturnValue({ entries: [], state: { kind: 'ready' }, complete: true, refreshing: false, served: true, typeTarget: undefined, refresh: () => Promise.resolve() } as ReturnType<typeof useKindRows>);
});

describe('the cluster a list reads', () => {
  it('is the one its route names, or the first when the route names none', () => {
    listOf('east', EAST);
    expect(useKindRows).toHaveBeenLastCalledWith(kind.type, 'east');
    listOf(undefined, EAST);
    expect(useKindRows).toHaveBeenLastCalledWith(kind.type, 'east');
  });

  it('is no other one when the cluster of its route is gone', () => {
    const page = listOf('west', EAST);
    expect(useKindRows).toHaveBeenLastCalledWith(kind.type, undefined);
    expect(page.source.state).toEqual({ kind: 'failed', message: CLUSTER_GONE_TEXT });
    expect(page.frame?.path).not.toContain('East');
  });

  it('is said to be missing only when the clusters are known', () => {
    expect(listOf('west', { data: undefined, isPending: true }).source.state).toEqual({ kind: 'loading' });
    expect(listOf(undefined, { data: [], isPending: false }).source.state).toEqual({ kind: 'failed', message: NO_CONNECTIONS_TEXT });
  });
});

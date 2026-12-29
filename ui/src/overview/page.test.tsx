import type { ContextV1, DetailListSection } from '@omniviewdev/runtime/ui/pages/v1';
import { useConnectionReadiness, useConnections } from '@omniviewdev/runtime/ui/v2';
import { renderHook } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { useOverviewPage } from './page';

// The Summary of a connection that is not connected: which connection it starts, and what it says and offers meanwhile.

vi.mock('@omniviewdev/runtime/ui/v2', async (original) => ({
  ...(await original<object>()),
  useConnections: vi.fn(),
  useConnectionReadiness: vi.fn(),
  useResourceTypes: () => ({ resourceTypes: { data: undefined } }),
  useConnectionFindings: () => undefined,
}));
vi.mock('../data/useClusterObjects', () => ({
  useClusterObjects: () => ({ objects: new Map(), nodes: [], storage: [], virtualMachines: [], containers: [], loading: false, error: undefined, refresh: () => Promise.resolve() }),
}));
vi.mock('../data/useKindRows', async (original) => ({ ...(await original<object>()), useKindRows: () => ({ entries: [], state: { kind: 'loading' } }) }));

const connect = vi.fn(() => Promise.resolve());
const retryByPress = vi.fn(() => Promise.resolve());

/** The one section of the Summary of `connection` (none: the route names no connection), with the plugin's only cluster `east` in `phase`. */
function sectionOf(connection: string | undefined, phase: string): DetailListSection {
  vi.mocked(useConnectionReadiness).mockImplementation(({ enabled }) => ({ phase: enabled === false ? 'checking' : phase, connect, retry: connect, retryByPress }) as unknown as ReturnType<typeof useConnectionReadiness>);
  const context = { plugin: 'proxmox', route: { page: 'overview', connection, params: {} } } as unknown as ContextV1;
  const { source } = renderHook(() => useOverviewPage(context)).result.current;
  const overview = source.view?.tabs.overview;
  if (overview?.kind !== 'overview') throw new Error('no overview');
  return overview.sections[0] as DetailListSection;
}

beforeEach(() => {
  connect.mockClear();
  retryByPress.mockClear();
  vi.mocked(useConnections).mockReturnValue({ connections: { data: [{ id: 'east', name: 'East' }], isPending: false } } as unknown as ReturnType<typeof useConnections>);
});

describe('the Summary of a connection that is not connected', () => {
  it('starts the only cluster when the route names none', () => {
    sectionOf(undefined, 'disconnected');
    expect(connect).toHaveBeenCalledTimes(1);
  });

  it('starts no other cluster for one that is not in the config any more, and leads to the clusters', () => {
    const section = sectionOf('west', 'disconnected');
    expect(connect).not.toHaveBeenCalled();
    expect(section).toMatchObject({ title: 'Cluster not found', rows: [{ to: { page: 'clusters' } }] });
  });

  it('says that it connects, with nothing to press', () => {
    const section = sectionOf('east', 'connecting');
    expect(section).toMatchObject({ title: 'Connecting', rows: [{ title: { text: 'Connecting to East' } }] });
    expect(section.action).toBeUndefined();
  });

  it('starts a cluster again that refused the login when a person presses Connect', () => {
    const section = sectionOf('east', 'unauthorized');
    expect(connect).not.toHaveBeenCalled();
    section.action?.onSelect();
    expect(retryByPress).toHaveBeenCalledTimes(1);
  });
});

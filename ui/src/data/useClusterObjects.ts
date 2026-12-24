import { useMemo } from 'react';

import { RESOURCE_KEYS } from '../constants';
import type { ProxmoxObject } from '../utils/format';

import type { Entry } from './entries';
import { useKindRows } from './useKindRows';

/**
 * Every node, storage entry and guest of a connection: per kind, and by Proxmox ID. Graph nodes carry only IDs; `objects` supplies names, status and records
 * for drawing and opening them.
 */
export function useClusterObjects(connectionID: string | undefined, options?: { readonly startOnce?: boolean }) {
  const nodes = useKindRows(RESOURCE_KEYS.node, connectionID, options);
  const storage = useKindRows(RESOURCE_KEYS.storage, connectionID, options);
  const vms = useKindRows(RESOURCE_KEYS.virtualMachine, connectionID, options);
  const containers = useKindRows(RESOURCE_KEYS.container, connectionID, options);
  const reads = [nodes, storage, vms, containers];

  const objects = useMemo(() => {
    const byId = new Map<string, Entry>();
    for (const list of [nodes.entries, storage.entries, vms.entries, containers.entries]) {
      for (const entry of list) byId.set(entry.id, entry);
    }
    return byId;
  }, [nodes.entries, storage.entries, vms.entries, containers.entries]);

  const data = (entries: readonly Entry[]): ProxmoxObject[] => entries.map((entry) => entry.data);
  const failed = reads.find((read) => read.state.kind === 'failed')?.state;
  return {
    objects,
    nodes: useMemo(() => data(nodes.entries), [nodes.entries]),
    storage: useMemo(() => data(storage.entries), [storage.entries]),
    virtualMachines: useMemo(() => data(vms.entries), [vms.entries]),
    containers: useMemo(() => data(containers.entries), [containers.entries]),
    loading: reads.some((read) => read.state.kind === 'loading' || !read.complete) && failed === undefined,
    error: failed?.kind === 'failed' ? (failed.message ?? 'The cluster could not be read.') : undefined,
    refresh: () => Promise.all(reads.map((read) => read.refresh())).then(() => undefined),
  };
}

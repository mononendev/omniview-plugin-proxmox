import type { DetailState } from '@omniviewdev/runtime/ui/pages/v1';
import { useMemo } from 'react';

import type { Entry } from './entries';
import { useKindRows } from './useKindRows';

export type ObjectView = {
  readonly entry: Entry | undefined;
  readonly state: DetailState;
  readonly refreshing: boolean;
  readonly refresh: () => Promise<void>;
};

/**
 * One object of a type in a connection, by its backend ID. The host reads one record of a type only through the type's collection here: Proxmox's
 * collections are one `/cluster/resources` call, so the page of an object reads the same snapshot the lists do.
 */
export function useObject(type: string, connectionID: string | undefined, id: string): ObjectView {
  const rows = useKindRows(type, connectionID);
  const { entries, state, complete, refreshing, refresh } = rows;
  const entry = useMemo(() => entries.find((candidate) => candidate.id === id), [entries, id]);
  const view = useMemo<DetailState>(() => {
    if (entry !== undefined) return { kind: 'ready' };
    if (state.kind === 'failed') return state;
    if (!complete) return { kind: 'loading' };
    return { kind: 'not-found', message: `${id} does not exist in this connection. It may have been deleted.` };
  }, [entry, state, complete, id]);
  return { entry, state: view, refreshing, refresh };
}

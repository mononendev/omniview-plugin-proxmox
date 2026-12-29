import {
  listSourceStateOf,
  useBinding,
  useConnectionReadiness,
  useResolvedResourceTarget,
  useResourceTypes,
  type BindingListState,
  type HostRecord,
  type ResourcesBinding,
  type TypeActionTarget,
} from '@omniviewdev/runtime/ui/v2';
import { useCallback, useEffect, useMemo, useRef } from 'react';

import { PLUGIN_ID } from '../constants';

import { entryOf, type Entry } from './entries';

const NO_ENTRIES: readonly Entry[] = [];
const NO_RECORDS: readonly HostRecord[] = [];
const LOADING: BindingListState = { kind: 'loading' };

export type KindRows = {
  readonly entries: readonly Entry[];
  readonly state: BindingListState;
  /** The rows are the whole set: the host says the snapshot is ready and complete. */
  readonly complete: boolean;
  /** A refresh runs on rows that stay on screen. */
  readonly refreshing: boolean;
  /** The connection serves the type (the catalog lists it). Not known until the catalog answers. */
  readonly served: boolean | undefined;
  /** The type this list lists, for the host to offer its rows' actions; only while the whole snapshot is read. */
  readonly typeTarget: TypeActionTarget | undefined;
  readonly refresh: () => Promise<void>;
};

/**
 * The objects of one type in a connection, read through the runtime's hooks only: the connection's readiness, the catalog, the resolved target of the type and the binding of its collection (followed live
 * when the type advertises updates). A connection is never started by a read; a page that opens on a stopped one asks for it once (`useStartOnce`).
 */
export function useKindRows(type: string, connectionID: string | undefined, { startOnce = true }: { readonly startOnce?: boolean } = {}): KindRows {
  const reading = connectionID !== undefined && connectionID !== '';
  const route = useMemo(() => ({ connection: connectionID ?? '' }), [connectionID]);
  const readiness = useConnectionReadiness({ pluginID: PLUGIN_ID, connectionID: route.connection, enabled: reading });
  const connected = readiness.phase === 'connected';
  const { phase, connect } = readiness;
  useStartOnce(startOnce && phase === 'disconnected', connect);
  const { resourceTypes } = useResourceTypes({ pluginID: PLUGIN_ID, route, enabled: reading && connected });
  const served = resourceTypes.data === undefined ? undefined : resourceTypes.data.some((candidate) => candidate.type === type);
  const target = useResolvedResourceTarget({ pluginID: PLUGIN_ID, route, type, enabled: reading && connected && served === true });
  const binding = useMemo<ResourcesBinding | undefined>(
    () => (reading && connected && served === true ? { source: 'resources', plugin: PLUGIN_ID, connection: route.connection, type } : undefined),
    [reading, connected, served, route.connection, type],
  );
  const collection = useBinding(binding);
  const { refresh: refreshCollection } = collection;
  const refresh = useCallback(() => (connected ? refreshCollection() : readiness.retry()), [connected, refreshCollection, readiness]);
  const retry = useCallback(() => {
    void refresh();
  }, [refresh]);
  const records = collection.data ?? NO_RECORDS;
  const entries = useMemo(() => (records.length === 0 ? NO_ENTRIES : records.map(entryOf)), [records]);

  const { state: data } = collection;
  const complete = data.phase === 'ready' && data.coverage === 'complete';
  const admitted = target.data;
  const typeTarget = useMemo<TypeActionTarget | undefined>(
    () => (admitted === undefined || !complete ? undefined : { provider: admitted.target.provider, authority: admitted.target.authority, type, scope: admitted.target.scope }),
    [admitted, complete, type],
  );

  let state: BindingListState;
  if (!reading) state = LOADING;
  else if (!connected) state = connectionState(phase, readiness.message, startOnce, retry);
  else if (resourceTypes.error !== null && resourceTypes.error !== undefined) state = { kind: 'failed', message: resourceTypes.error.message, retry };
  else if (served === false) state = { kind: 'failed', message: 'This connection does not serve this resource type.' };
  else if (served === undefined) state = LOADING;
  else state = listSourceStateOf(data, retry);

  return { entries, state, complete, refreshing: data.phase === 'loading' && entries.length > 0, served, typeTarget, refresh };
}

function connectionState(phase: string, message: string | undefined, startOnce: boolean, retry: () => void): BindingListState {
  switch (phase) {
    case 'disconnected':
      // A page that starts the connection asks once (`useStartOnce`); until the host answers, it waits.
      return startOnce ? LOADING : { kind: 'failed', message: 'The connection is not connected.', retry };
    case 'checking':
    case 'connecting':
      return LOADING;
    case 'unauthorized':
      return { kind: 'failed', message: message ?? 'The connection needs new credentials.', retry };
    case 'forbidden':
      return { kind: 'failed', message: message ?? 'Access to the connection is denied.' };
    case 'not-found':
      return { kind: 'failed', message: 'The connection no longer exists.' };
    default:
      return { kind: 'failed', message: message ?? 'The connection could not be read.', retry };
  }
}

/**
 * Starts the connection a page is opened on when the first answer about it says that it is stopped. It asks once for each connection the page reads, and never after the connection was up: one that a
 * person disconnects behind the page stays disconnected.
 */
export function useStartOnOpen(connectionID: string | undefined, phase: string, start: () => Promise<void>): void {
  const answered = useRef<string | undefined>(undefined);
  useEffect(() => {
    if (connectionID === undefined || phase === 'checking' || answered.current === connectionID) return;
    answered.current = connectionID;
    if (phase === 'disconnected') void start();
  }, [connectionID, phase, start]);
}

/** Calls `start` once each time `when` begins to hold: an open list or detail page starts the connection it finds stopped, as the Kubernetes plugin's pages do, also after a person disconnects it. */
export function useStartOnce(when: boolean, start: () => Promise<void>): void {
  const asked = useRef(false);
  useEffect(() => {
    if (!when) {
      asked.current = false;
    } else if (!asked.current) {
      asked.current = true;
      void start();
    }
  }, [when, start]);
}

import { callAction, jsonToValue, parseAppError, valueToJSON, type PluginActionRequest } from '@omniviewdev/runtime/ui/v2';
import { useEffect, useState } from 'react';

import { PLUGIN_ID } from '../constants';

// Why a cluster file gave no cluster, in the plugin's own words (`cluster-files`, `pkg/plugin/resource/files_action.go`): the host says only that its connections could not be read. A page of scope `plugin` alone may ask.

export type ClusterFile = {
  readonly file: string;
  readonly state: 'read' | 'missing' | 'failed';
  readonly reason: string;
  /** The file has a key this version does not know. */
  readonly newer: boolean;
  /** The clusters whose ssh section was refused. */
  readonly ssh: readonly { readonly cluster: string; readonly reason: string }[];
};

const text = (value: unknown): string => (typeof value === 'string' ? value : '');
const objects = (value: unknown): readonly Record<string, unknown>[] => (Array.isArray(value) ? value.filter((item): item is Record<string, unknown> => typeof item === 'object' && item !== null) : []);

/** Reads the answer of `cluster-files` (as JSON). */
export function clusterFilesOf(answer: unknown): readonly ClusterFile[] {
  return objects((answer as { readonly files?: unknown } | null | undefined)?.files).map((item) => ({
    file: text(item.file),
    state: item.state === 'missing' || item.state === 'failed' ? item.state : 'read',
    reason: text(item.reason),
    newer: item.newer === true,
    ssh: objects(item.ssh).map((section) => ({ cluster: text(section.cluster), reason: text(section.reason) })),
  }));
}

const NONE: ClusterFilesRead = { files: [], failed: undefined };

export type ClusterFilesRead = { readonly files: readonly ClusterFile[]; /** Why the files could not be asked about. */ readonly failed: string | undefined };

/** What became of each cluster file, read when `ready` and again whenever `version` changes. */
export function useClusterFiles(ready: boolean, version: string): ClusterFilesRead {
  const [read, setRead] = useState(NONE);
  useEffect(() => {
    if (!ready) return undefined;
    const abort = new AbortController();
    const request: PluginActionRequest = { route: { connection: '' }, action: 'cluster-files', input: jsonToValue({}) };
    callAction({ pluginID: PLUGIN_ID, request, signal: abort.signal })
      .then((answer) => {
        if (!abort.signal.aborted) setRead({ files: clusterFilesOf(valueToJSON(answer)), failed: undefined });
      })
      // What was read before is not what the files are now.
      .catch((failure: unknown) => {
        if (!abort.signal.aborted) setRead({ files: [], failed: parseAppError(failure).detail });
      });
    return () => abort.abort();
  }, [ready, version]);
  return read;
}

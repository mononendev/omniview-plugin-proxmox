import { valueToJSON } from '@omniviewdev/runtime/ui/v2';

/** One key of a VM's pending configuration: its current value, the value staged for the next start and whether a removal is staged. */
export type PendingEntry = { key: string; value?: string; pending?: string; delete?: number };

const scalar = (value: unknown): string | undefined => (typeof value === 'string' || typeof value === 'number' || typeof value === 'bigint' ? String(value) : undefined);

/** Decodes the `pending` action's output (`{ entries }`). */
export function parseEntries(answer: unknown): PendingEntry[] {
  if (!answer || typeof answer !== 'object' || !('entries' in answer) || !Array.isArray(answer.entries)) {
    throw new Error('Invalid pending configuration response');
  }
  return answer.entries.map((entry: unknown) => {
    if (!entry || typeof entry !== 'object' || !('key' in entry) || typeof entry.key !== 'string') {
      throw new Error('Invalid pending configuration entry');
    }
    const result: PendingEntry = { key: entry.key };
    const value = 'value' in entry ? scalar(entry.value) : undefined;
    const pending = 'pending' in entry ? scalar(entry.pending) : undefined;
    if (value !== undefined) result.value = value;
    if (pending !== undefined) result.pending = pending;
    if ('delete' in entry && (typeof entry.delete === 'number' || typeof entry.delete === 'bigint')) result.delete = Number(entry.delete);
    return result;
  });
}

/** The entries that stage a change, by key. */
export function changesOf(entries: readonly PendingEntry[]): PendingEntry[] {
  return entries.filter((entry) => entry.pending !== undefined || Boolean(entry.delete)).sort((a, b) => a.key.localeCompare(b.key));
}

/** The pending value in words: its value, or `Not set`, and what a staged removal is. */
export function pendingText(entry: PendingEntry): string {
  const value = entry.pending !== undefined ? entry.pending : 'Not set';
  return entry.delete ? `${value} (${entry.delete === 2 ? 'force removal' : 'remove'})` : value;
}

/** Reads the answer of a `pending` action. */
export const entriesOfAnswer = (answer: Parameters<typeof valueToJSON>[0]): PendingEntry[] => parseEntries(valueToJSON(answer));

// A write of the guest's configuration changes what its pending table shows. The sheet that wrote it says so here, and the table of the guest reads again: one signal for the page, by connection and id.
type Listener = (changed: { readonly connection: string; readonly id: string }) => void;
const listeners = new Set<Listener>();

/** Calls `listener` after a configuration write; answers what stops it. */
export function onConfigChanged(listener: Listener): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

/** Says that the configuration of a guest was written. */
export function configChanged(connection: string, id: string): void {
  for (const listener of listeners) listener({ connection, id });
}

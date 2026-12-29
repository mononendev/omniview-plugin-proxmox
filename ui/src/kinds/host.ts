import type { PanelHostV1 } from '@omniviewdev/runtime/ui/pages/v1';

import type { Entry } from '../data/entries';
import type { ShellSettings } from '../shell';

// A row's menu is a function of the row alone (`ListPageDefinition.rowMenu`), while what it opens a shell or logs with is the page's panel handle, which the host gives the page's hook. The hook of
// a list leaves its handle here, by connection, and a menu reads it when it opens.

type Window = {
  readonly panel: PanelHostV1 | undefined;
  readonly scope: string;
  readonly shell: ShellSettings;
  /** The newest entry of an object that the list shows now, for a shell whose record is replaced while it starts. */
  readonly latest: (id: string) => Entry | undefined;
  /** Told when the host could not open the shell of an object: the list says so. */
  readonly shellFailed: (entry: Entry) => void;
};

// By connection and type: the list of another type of the same connection, which the window can keep mounted in another tab or in its history, holds other rows.
const windows = new Map<string, Window>();
const keyOf = (connection: string, type: string): string => `${connection}\n${type}`;

/** Remembers what the list of a type in a connection was given; answers the function that forgets it. */
export function holdWindow(connection: string, type: string, held: Window): () => void {
  const key = keyOf(connection, type);
  windows.set(key, held);
  return () => {
    if (windows.get(key) === held) windows.delete(key);
  };
}

/** What the list of a type in a connection was given, when it is mounted. */
export const windowOf = (connection: string, type: string): Window | undefined => windows.get(keyOf(connection, type));

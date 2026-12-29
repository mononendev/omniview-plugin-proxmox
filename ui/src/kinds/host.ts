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

const windows = new Map<string, Window>();

/** Remembers what the page of a connection was given; answers the function that forgets it. */
export function holdWindow(connection: string, held: Window): () => void {
  windows.set(connection, held);
  return () => {
    if (windows.get(connection) === held) windows.delete(connection);
  };
}

/** What the page of a connection was given, when it is on screen. */
export const windowOf = (connection: string): Window | undefined => windows.get(connection);

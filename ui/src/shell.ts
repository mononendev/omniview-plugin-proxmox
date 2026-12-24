import type { MenuItem } from '@omniviewdev/kit';
import type { PanelHostV1 } from '@omniviewdev/runtime/ui/pages/v1';
import { extensionRootOf } from '@omniviewdev/runtime/ui/v2';

import { RESOURCE_KEYS } from './constants';
import type { Entry } from './data/entries';
import { kindOf } from './kinds';
import { isTemplateEntry } from './kinds/guest';

// "Open shell" of a node, a container and a virtual machine, which the backend serves as the exec capability: the node's login shell (Proxmox's termproxy), the container's console and the virtual
// machine's serial console, which needs a serial port in the guest (`serial0`). The press asks the host to open the shell in its terminal tool, for the record the page shows; it is the host that connects.

/** The serial port a virtual machine's console attaches to; the guest needs the port. */
export const VM_SERIAL = 'serial0';

export const NO_TERMINAL = 'This version of Omniview cannot open a shell.';
export const NO_WITNESS = 'Shell needs a verified, current object in this connection.';

/** The types that have a shell. */
export const SHELL_TYPES: ReadonlySet<string> = new Set([RESOURCE_KEYS.node, RESOURCE_KEYS.virtualMachine, RESOURCE_KEYS.container]);

/** Why the shell of an object cannot be opened, or nothing when it can: a node needs to be online, a guest to be running. */
export function shellUnavailable(entry: Entry): string | undefined {
  if (!SHELL_TYPES.has(entry.type)) return 'This type has no shell.';
  if (entry.type === RESOURCE_KEYS.node) return entry.data.status === 'online' ? undefined : 'The node is not online.';
  if (isTemplateEntry(entry)) return 'A template cannot run.';
  return entry.data.status === 'running' ? undefined : 'The guest is not running.';
}

/** The selectors the exec backend reads for a type: a virtual machine's serial port, none for the others. */
export function shellParams(type: string): Readonly<Record<string, string>> {
  return type === RESOURCE_KEYS.virtualMachine ? { serial: VM_SERIAL } : {};
}

export type ShellCommand = { readonly disabledReason?: string; readonly open: () => void };

/**
 * The Shell command of one object: what pressing it does, and why it cannot be pressed. The host's reason comes first (no terminal tool, no witness of the record), then the object's own. The
 * record must be the one a followed collection delivered (`extensionRootOf`): a shell is opened only for an object the host vouches for.
 */
export function shellCommand(terminal: PanelHostV1['terminal'], entry: Entry | undefined, onFailed?: () => void): ShellCommand {
  const none = (disabledReason: string): ShellCommand => ({ disabledReason, open: () => undefined });
  if (terminal === undefined) return none(NO_TERMINAL);
  if (entry === undefined || extensionRootOf(entry.record) === undefined) return none(NO_WITNESS);
  const reason = shellUnavailable(entry);
  if (reason !== undefined) return none(reason);
  const detail = kindOf(entry.type)?.detailPage;
  if (detail === undefined) return none('This type has no page.');
  const params = shellParams(entry.type);
  return {
    open: () => {
      try {
        void terminal.open({ record: entry.record, route: { page: detail, params: { id: entry.id, ...params } }, params, title: entry.id }).catch(() => onFailed?.());
      } catch {
        onFailed?.();
      }
    },
  };
}

/** The Shell item of a row's menu, or none for a type that has no shell. */
export function shellMenuItem(terminal: PanelHostV1['terminal'], entry: Entry): MenuItem | undefined {
  if (!SHELL_TYPES.has(entry.type)) return undefined;
  const { disabledReason, open } = shellCommand(terminal, entry);
  return { kind: 'action', id: 'shell', label: 'Open shell', icon: 'square-terminal', ...(disabledReason === undefined ? {} : { disabled: disabledReason }), onSelect: open };
}

import type { MenuItem } from '@omniviewdev/kit';
import type { PanelHostV1 } from '@omniviewdev/runtime/ui/pages/v1';
import { extensionRootOf } from '@omniviewdev/runtime/ui/v2';

import { RESOURCE_KEYS } from './constants';
import type { Entry } from './data/entries';
import { kindOf } from './kinds';
import { isTemplateEntry } from './kinds/guest';

// "Open shell" of a node, a container and a virtual machine, which the backend serves as the exec capability. A node and a container open in one of two modes, which the person chooses: `ssh` (the
// node's login shell, or `pct enter <vmid>` on the container's node, over the node's SSH connection) and `termproxy` (Proxmox's API console). A virtual machine opens its serial console, which needs a
// serial port in the guest (`serial0`). The Shell button opens the cluster's default mode; the menu offers each mode, and says why one cannot be used. Nothing switches modes by itself. The press asks the
// host to open the shell in its terminal tool, for the record the page shows; it is the host that connects.

/** The serial port a virtual machine's console attaches to; the guest needs the port. */
export const VM_SERIAL = 'serial0';

export const NO_TERMINAL = 'This version of Omniview cannot open a shell.';
export const NO_WITNESS = 'Shell needs a verified, current object in this connection.';
export const NO_SSH = 'SSH is not configured for this cluster: add an ssh section to its entry in clusters.yaml.';

/** The types that have a shell. */
export const SHELL_TYPES: ReadonlySet<string> = new Set([RESOURCE_KEYS.node, RESOURCE_KEYS.virtualMachine, RESOURCE_KEYS.container]);

/** How a shell opens. */
export type ShellMode = 'ssh' | 'termproxy' | 'serial';

/** What the menu calls each mode. */
export const MODE_LABELS: Readonly<Record<ShellMode, string>> = { ssh: 'SSH', termproxy: 'Console (API)', serial: 'Serial console' };

/** What a connection says about its shells (`Connection.data`): whether the cluster has an ssh section, and the mode its Shell button opens. */
export type ShellSettings = { readonly ssh: boolean; readonly defaultMode: 'ssh' | 'termproxy' };

/** A connection the page does not know yet: no SSH, and the API console. */
export const NO_SSH_SETTINGS: ShellSettings = { ssh: false, defaultMode: 'termproxy' };

/** Reads the shell settings of a connection from the two keys the backend puts in its data (`ssh_enabled`, `shell_default`). */
export function shellSettingsOf(connection: { readonly data?: Readonly<Record<string, unknown>> } | undefined): ShellSettings {
  const data = connection?.data;
  if (data?.ssh_enabled !== true) return NO_SSH_SETTINGS;
  return { ssh: true, defaultMode: data.shell_default === 'termproxy' ? 'termproxy' : 'ssh' };
}

/** The modes a type's shell opens in. */
export function modesOf(type: string): readonly ShellMode[] {
  if (type === RESOURCE_KEYS.virtualMachine) return ['serial'];
  return SHELL_TYPES.has(type) ? ['ssh', 'termproxy'] : [];
}

/** The mode the Shell button opens: a virtual machine's serial console, else the cluster's default, which is the API console on a cluster without SSH. */
export function defaultModeOf(type: string, settings: ShellSettings): ShellMode {
  if (type === RESOURCE_KEYS.virtualMachine) return 'serial';
  return settings.ssh ? settings.defaultMode : 'termproxy';
}

/** Why a mode cannot be used on the cluster, or nothing when it can. */
export function modeUnavailable(mode: ShellMode, settings: ShellSettings): string | undefined {
  return mode === 'ssh' && !settings.ssh ? NO_SSH : undefined;
}

/** Why the shell of an object cannot be opened, or nothing when it can: a node needs to be online, a guest to be running. */
export function shellUnavailable(entry: Entry): string | undefined {
  if (!SHELL_TYPES.has(entry.type)) return 'This type has no shell.';
  if (entry.type === RESOURCE_KEYS.node) return entry.data.status === 'online' ? undefined : 'The node is not online.';
  if (isTemplateEntry(entry)) return 'A template cannot run.';
  return entry.data.status === 'running' ? undefined : 'The guest is not running.';
}

/** The selectors the exec backend reads for a type, and nothing else: a virtual machine's serial port, the mode for the others. */
export function shellParams(type: string, mode: ShellMode): Readonly<Record<string, string>> {
  return type === RESOURCE_KEYS.virtualMachine ? { serial: VM_SERIAL } : { mode };
}

export type ShellCommand = { readonly disabledReason?: string; readonly open: () => void };

export type ShellOptions = {
  /** Told when the host could not open the shell. */
  readonly onFailed?: (() => void) | undefined;
  /** The mode; the cluster's default when absent. */
  readonly mode?: ShellMode | undefined;
  /** The object's newest entry, which the page holds: a press whose record was replaced while the shell started is tried again with it. */
  readonly latest?: (() => Entry | undefined) | undefined;
};

/**
 * How many times a press opens the shell again when the record it was made for was replaced while it started. Omniview 0.37 ends the launch of a shell whose record the collection replaces before the shell
 * is up ("[Process ended]"), and the record of a running node or guest is replaced at each poll (its CPU, memory and uptime), so a press can meet one. The tab of that launch stays, ended. Once is enough:
 * the next poll is seconds away. The host gives a login that failed the same words, so more tries could be more failed logins on the node.
 */
const SHELL_RETRIES = 1;

/**
 * How long a launch that failed waits for the newer record before it says so. The host ends the launch as it publishes the new record, before the page or the list has drawn it, so the newest entry they
 * hold is still the old one for a moment.
 */
export const NEWER_RECORD_WAIT_MS = 2000;
const NEWER_RECORD_POLL_MS = 100;

/**
 * The Shell command of one object in one mode (the cluster's default when none is given): what pressing it does, and why it cannot be pressed. The host's reason comes first (no terminal tool, no
 * witness of the record), then the object's own, then the mode's. The record must be the one a followed collection delivered (`extensionRootOf`): a shell is opened only for an object the host vouches for.
 */
export function shellCommand(terminal: PanelHostV1['terminal'], entry: Entry | undefined, settings: ShellSettings, { onFailed, mode, latest }: ShellOptions = {}): ShellCommand {
  const none = (disabledReason: string): ShellCommand => ({ disabledReason, open: () => undefined });
  if (terminal === undefined) return none(NO_TERMINAL);
  if (entry === undefined || extensionRootOf(entry.record) === undefined) return none(NO_WITNESS);
  const reason = shellUnavailable(entry);
  if (reason !== undefined) return none(reason);
  const detail = kindOf(entry.type)?.detailPage;
  if (detail === undefined) return none('This type has no page.');
  const chosen = mode ?? defaultModeOf(entry.type, settings);
  const unavailable = modeUnavailable(chosen, settings);
  if (unavailable !== undefined) return none(unavailable);
  const params = shellParams(entry.type, chosen);
  const title = modesOf(entry.type).length > 1 ? `${entry.id} · ${MODE_LABELS[chosen]}` : entry.id;
  // The newest record of the object, if it is not `than`, the host still vouches for it and it can still have a shell.
  const newer = (than: Entry): Entry | undefined => {
    const next = latest?.();
    return next !== undefined && next.id === than.id && next.record !== than.record && extensionRootOf(next.record) !== undefined && shellUnavailable(next) === undefined ? next : undefined;
  };
  const launch = (current: Entry, retries: number) => {
    const failed = () => {
      if (retries === 0 || latest === undefined) {
        onFailed?.();
        return;
      }
      const until = Date.now() + NEWER_RECORD_WAIT_MS;
      const look = () => {
        const next = newer(current);
        if (next !== undefined) launch(next, retries - 1);
        else if (Date.now() < until) setTimeout(look, NEWER_RECORD_POLL_MS);
        else onFailed?.();
      };
      look();
    };
    try {
      void terminal.open({ record: current.record, route: { page: detail, params: { id: current.id, ...params } }, params, title }).catch(failed);
    } catch {
      failed();
    }
  };
  // A menu is drawn from the record of the moment it opened; the press takes the newest one.
  return { open: () => launch(newer(entry) ?? entry, SHELL_RETRIES) };
}

/** One menu item per mode of the object: the default one marked, one that cannot be used with its reason. */
export function shellModeItems(terminal: PanelHostV1['terminal'], entry: Entry, settings: ShellSettings, options: Omit<ShellOptions, 'mode'> = {}): MenuItem[] {
  const fallback = defaultModeOf(entry.type, settings);
  return modesOf(entry.type).map((mode) => {
    const { disabledReason, open } = shellCommand(terminal, entry, settings, { ...options, mode });
    return {
      kind: 'action',
      id: `shell-${mode}`,
      label: MODE_LABELS[mode],
      icon: mode === 'ssh' ? 'key-round' : 'square-terminal',
      ...(mode === fallback ? { metadata: 'Default' } : {}),
      ...(disabledReason === undefined ? {} : { disabled: disabledReason }),
      onSelect: open,
    };
  });
}

/** The Shell items of a row's menu: Open shell in the default mode and, for a type with more than one mode, a submenu of them. None for a type that has no shell. */
export function shellMenuItems(terminal: PanelHostV1['terminal'], entry: Entry, settings: ShellSettings, options: Omit<ShellOptions, 'mode'> = {}): MenuItem[] {
  if (!SHELL_TYPES.has(entry.type)) return [];
  const { disabledReason, open } = shellCommand(terminal, entry, settings, options);
  const items: MenuItem[] = [{ kind: 'action', id: 'shell', label: 'Open shell', icon: 'square-terminal', ...(disabledReason === undefined ? {} : { disabled: disabledReason }), onSelect: open }];
  if (modesOf(entry.type).length > 1) items.push({ kind: 'submenu', id: 'shell-modes', label: 'Open shell with', icon: 'square-terminal', items: shellModeItems(terminal, entry, settings, options) });
  return items;
}

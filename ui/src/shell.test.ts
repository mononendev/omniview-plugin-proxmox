import type { PanelHostV1 } from '@omniviewdev/runtime/ui/pages/v1';
import * as runtime from '@omniviewdev/runtime/ui/v2';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { RESOURCE_KEYS } from './constants';
import { entryOf } from './kinds/testing';
import { logsCommand, logTarget, NO_LOGS_PANEL } from './logs';
import { NEWER_RECORD_WAIT_MS, NO_SSH, NO_SSH_SETTINGS, NO_TERMINAL, NO_WITNESS, shellCommand, shellMenuItems, shellSettingsOf, type ShellSettings } from './shell';

vi.mock('@omniviewdev/runtime/ui/v2', async (load) => ({ ...(await load<typeof runtime>()), extensionRootOf: vi.fn() }));

const root = Object.freeze({}) as runtime.ExtensionRootV1;
const open = vi.fn<NonNullable<PanelHostV1['terminal']>['open']>();
const terminal = { open };
const vm = (status: string, extra: Record<string, unknown> = {}) => entryOf(RESOURCE_KEYS.virtualMachine, 'qemu/100', { vmid: 100, name: 'web', node: 'pve1', status, ...extra });
const node = entryOf(RESOURCE_KEYS.node, 'node/pve1', { node: 'pve1', status: 'online' });
const ct = entryOf(RESOURCE_KEYS.container, 'lxc/200', { vmid: 200, node: 'pve1', status: 'running' });
const SSH: ShellSettings = { ssh: true, defaultMode: 'ssh' };

beforeEach(() => {
  open.mockReset().mockResolvedValue(undefined);
  vi.mocked(runtime.extensionRootOf).mockReturnValue(root);
});

describe('the shell command', () => {
  it('gives a reason when the host has no terminal, and when no followed collection vouches for the object', () => {
    expect(shellCommand(undefined, vm('running'), SSH).disabledReason).toBe(NO_TERMINAL);
    vi.mocked(runtime.extensionRootOf).mockReturnValue(undefined);
    expect(shellCommand(terminal, vm('running'), SSH).disabledReason).toBe(NO_WITNESS);
  });

  it('is for a running guest and an online node only', () => {
    expect(shellCommand(terminal, vm('stopped'), SSH).disabledReason).toBe('The guest is not running.');
    expect(shellCommand(terminal, vm('running', { template: 1 }), SSH).disabledReason).toBe('A template cannot run.');
    expect(shellCommand(terminal, entryOf(RESOURCE_KEYS.node, 'node/pve1', { node: 'pve1', status: 'offline' }), SSH).disabledReason).toBe('The node is not online.');
    expect(shellCommand(terminal, entryOf(RESOURCE_KEYS.storage, 'storage/pve1/local', {}), SSH).disabledReason).toBe('This type has no shell.');
  });

  it('opens a virtual machine’s serial console whatever the cluster’s default', () => {
    const machine = vm('running');
    expect(shellCommand(terminal, machine, SSH).disabledReason).toBeUndefined();
    shellCommand(terminal, machine, SSH).open();
    expect(open).toHaveBeenLastCalledWith({ record: machine.record, route: { page: 'virtual-machine', params: { id: 'qemu/100', serial: 'serial0' } }, params: { serial: 'serial0' }, title: 'qemu/100' });
  });

  it('opens a node and a container in the cluster’s default mode, and names the mode it opens', () => {
    shellCommand(terminal, node, SSH).open();
    expect(open).toHaveBeenLastCalledWith(expect.objectContaining({ route: { page: 'node', params: { id: 'node/pve1', mode: 'ssh' } }, params: { mode: 'ssh' }, title: 'node/pve1 · SSH' }));
    shellCommand(terminal, ct, { ssh: true, defaultMode: 'termproxy' }).open();
    expect(open).toHaveBeenLastCalledWith(expect.objectContaining({ params: { mode: 'termproxy' }, title: 'lxc/200 · Console (API)' }));
    shellCommand(terminal, node, NO_SSH_SETTINGS).open();
    expect(open).toHaveBeenLastCalledWith(expect.objectContaining({ params: { mode: 'termproxy' } }));
  });

  it('refuses SSH on a cluster without it, with the reason, and never opens another mode instead', () => {
    const command = shellCommand(terminal, node, NO_SSH_SETTINGS, { mode: 'ssh' });
    expect(command.disabledReason).toBe(NO_SSH);
    command.open();
    expect(open).not.toHaveBeenCalled();
  });

  it('reads the settings from the connection’s data only', () => {
    expect(shellSettingsOf(undefined)).toEqual(NO_SSH_SETTINGS);
    expect(shellSettingsOf({ data: { ssh_enabled: 'true', shell_default: 'ssh' } })).toEqual(NO_SSH_SETTINGS);
    expect(shellSettingsOf({ data: { ssh_enabled: true, shell_default: 'ssh' } })).toEqual(SSH);
    expect(shellSettingsOf({ data: { ssh_enabled: true, shell_default: 'termproxy' } })).toEqual({ ssh: true, defaultMode: 'termproxy' });
    expect(shellSettingsOf({ data: { ssh_enabled: true, shell_default: 'other' } })).toEqual(SSH);
  });

  it('offers each mode in the row menu, the default marked and an unusable one with its reason', () => {
    const [primary, modes] = shellMenuItems(terminal, node, NO_SSH_SETTINGS);
    expect(primary).toMatchObject({ id: 'shell', label: 'Open shell' });
    expect(modes).toMatchObject({
      kind: 'submenu',
      items: [
        { id: 'shell-ssh', label: 'SSH', disabled: NO_SSH },
        { id: 'shell-termproxy', label: 'Console (API)', metadata: 'Default' },
      ],
    });
    expect(shellMenuItems(terminal, vm('running'), SSH)).toHaveLength(1);
  });

  it('tells a refused open, and offers menu items only to a type that has a shell', () => {
    open.mockRejectedValue(new Error('no'));
    const failed = vi.fn();
    shellCommand(terminal, vm('running'), SSH, { onFailed: failed }).open();
    return vi.waitFor(() => {
      expect(failed).toHaveBeenCalledOnce();
      expect(shellMenuItems(terminal, entryOf(RESOURCE_KEYS.task, 'UPID:pve1:1', {}), SSH)).toEqual([]);
      expect(shellMenuItems(terminal, vm('stopped'), SSH)[0]).toMatchObject({ id: 'shell', disabled: 'The guest is not running.' });
    });
  });
});

describe('a shell whose record is replaced while it starts', () => {
  it('opens with the newest record, which a menu opened before it was replaced does not have', async () => {
    const shown = vm('running', { cpu: 0.1 });
    const newest = vm('running', { cpu: 0.2 });
    shellCommand(terminal, shown, SSH, { latest: () => newest }).open();
    await vi.waitFor(() => expect(open).toHaveBeenCalledOnce());
    expect(open.mock.calls[0]![0].record).toBe(newest.record);
  });

  it('opens again once the page or the list has the newer record, which the host published before they drew it', async () => {
    const first = vm('running', { cpu: 0.1 });
    const newer = vm('running', { cpu: 0.2 });
    let held = first;
    open.mockImplementationOnce(() => {
      // The host ends the launch as it publishes the newer record; the page draws it a moment later.
      setTimeout(() => {
        held = newer;
      }, 300);
      return Promise.reject(new Error('This resource shell is unavailable.'));
    });
    const failed = vi.fn();
    shellCommand(terminal, first, SSH, { onFailed: failed, latest: () => held }).open();
    await vi.waitFor(() => expect(open).toHaveBeenCalledTimes(2), { timeout: 1500 });
    expect(open.mock.calls[1]![0].record).toBe(newer.record);
    expect(failed).not.toHaveBeenCalled();
  });

  it('says that it failed when no newer record comes, and never opens a guest that stopped meanwhile', async () => {
    const first = vm('running');
    open.mockRejectedValue(new Error('no'));
    const failed = vi.fn();
    shellCommand(terminal, first, SSH, { onFailed: failed, latest: () => first }).open();
    await vi.waitFor(() => expect(failed).toHaveBeenCalledOnce(), { timeout: NEWER_RECORD_WAIT_MS + 1000 });
    expect(open).toHaveBeenCalledOnce();

    open.mockClear();
    const stopped = vm('stopped');
    const gone = vi.fn();
    shellCommand(terminal, first, SSH, { onFailed: gone, latest: () => stopped }).open();
    await vi.waitFor(() => expect(gone).toHaveBeenCalledOnce(), { timeout: NEWER_RECORD_WAIT_MS + 1000 });
    expect(open).toHaveBeenCalledOnce();
    expect(open.mock.calls[0]![0].record).toBe(first.record);
  });

  it('logs in twice at most when every launch fails and the record changes each time', async () => {
    let cpu = 0;
    open.mockRejectedValue(new Error('This resource shell is unavailable.'));
    const failed = vi.fn();
    shellCommand(terminal, vm('running'), SSH, { onFailed: failed, latest: () => vm('running', { cpu: ++cpu }) }).open();
    await vi.waitFor(() => expect(failed).toHaveBeenCalledOnce());
    expect(open).toHaveBeenCalledTimes(2);
  });

  it('gives the row menu the same retry and words as the page', async () => {
    const first = vm('running', { cpu: 0.1 });
    open.mockRejectedValue(new Error('no'));
    const failed = vi.fn();
    const [item] = shellMenuItems(terminal, first, SSH, { onFailed: failed, latest: () => first });
    (item as { onSelect: () => void }).onSelect();
    await vi.waitFor(() => expect(failed).toHaveBeenCalledOnce(), { timeout: NEWER_RECORD_WAIT_MS + 1000 });
  });
});

describe('the logs command', () => {
  const node = entryOf(RESOURCE_KEYS.node, 'node/pve1', { node: 'pve1', status: 'online' });

  it('gives a reason when the host has no panel, and for a type that has no logs', () => {
    expect(logsCommand(undefined, node, 'east').disabledReason).toBe(NO_LOGS_PANEL);
    const panel = { logs: { open: vi.fn() } } as unknown as PanelHostV1;
    expect(logsCommand(panel, vm('running'), 'east').disabledReason).toBe('This type has no logs.');
  });

  it('asks the host to open the session of the object, named by its connection and id', () => {
    const logs = { open: vi.fn() };
    logsCommand({ logs } as unknown as PanelHostV1, node, 'east').open();
    expect(logs.open).toHaveBeenCalledOnce();
    const target = logs.open.mock.calls[0]?.[0] as ReturnType<typeof logTarget>;
    expect(target).toMatchObject({ id: 'log/east/proxmox%3A%3Av1%3A%3ANode/node%2Fpve1', title: 'pve1', scope: 'east', resource: { kind: 'Node', route: { page: 'node', connection: 'east', params: { id: 'node/pve1' } } } });
  });
});

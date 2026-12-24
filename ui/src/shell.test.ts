import type { PanelHostV1 } from '@omniviewdev/runtime/ui/pages/v1';
import * as runtime from '@omniviewdev/runtime/ui/v2';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { RESOURCE_KEYS } from './constants';
import { entryOf } from './kinds/testing';
import { logsCommand, logTarget, NO_LOGS_PANEL } from './logs';
import { NO_TERMINAL, NO_WITNESS, shellCommand, shellMenuItem } from './shell';

vi.mock('@omniviewdev/runtime/ui/v2', async (load) => ({ ...(await load<typeof runtime>()), extensionRootOf: vi.fn() }));

const root = Object.freeze({}) as runtime.ExtensionRootV1;
const open = vi.fn<NonNullable<PanelHostV1['terminal']>['open']>();
const terminal = { open };
const vm = (status: string, extra: Record<string, unknown> = {}) => entryOf(RESOURCE_KEYS.virtualMachine, 'qemu/100', { vmid: 100, name: 'web', node: 'pve1', status, ...extra });

beforeEach(() => {
  open.mockReset().mockResolvedValue(undefined);
  vi.mocked(runtime.extensionRootOf).mockReturnValue(root);
});

describe('the shell command', () => {
  it('gives a reason when the host has no terminal, and when no followed collection vouches for the object', () => {
    expect(shellCommand(undefined, vm('running')).disabledReason).toBe(NO_TERMINAL);
    vi.mocked(runtime.extensionRootOf).mockReturnValue(undefined);
    expect(shellCommand(terminal, vm('running')).disabledReason).toBe(NO_WITNESS);
  });

  it('is for a running guest and an online node only', () => {
    expect(shellCommand(terminal, vm('stopped')).disabledReason).toBe('The guest is not running.');
    expect(shellCommand(terminal, vm('running', { template: 1 })).disabledReason).toBe('A template cannot run.');
    expect(shellCommand(terminal, entryOf(RESOURCE_KEYS.node, 'node/pve1', { node: 'pve1', status: 'offline' })).disabledReason).toBe('The node is not online.');
    expect(shellCommand(terminal, entryOf(RESOURCE_KEYS.storage, 'storage/pve1/local', {})).disabledReason).toBe('This type has no shell.');
  });

  it('opens a virtual machine’s serial console, and a node’s and a container’s login shell', () => {
    const machine = vm('running');
    expect(shellCommand(terminal, machine).disabledReason).toBeUndefined();
    shellCommand(terminal, machine).open();
    expect(open).toHaveBeenLastCalledWith({ record: machine.record, route: { page: 'virtual-machine', params: { id: 'qemu/100', serial: 'serial0' } }, params: { serial: 'serial0' }, title: 'qemu/100' });
    const node = entryOf(RESOURCE_KEYS.node, 'node/pve1', { node: 'pve1', status: 'online' });
    shellCommand(terminal, node).open();
    expect(open).toHaveBeenLastCalledWith(expect.objectContaining({ route: { page: 'node', params: { id: 'node/pve1' } }, params: {} }));
  });

  it('tells a refused open, and offers a menu item only to a type that has a shell', () => {
    open.mockRejectedValue(new Error('no'));
    const failed = vi.fn();
    shellCommand(terminal, vm('running'), failed).open();
    return vi.waitFor(() => {
      expect(failed).toHaveBeenCalledOnce();
      expect(shellMenuItem(terminal, entryOf(RESOURCE_KEYS.task, 'UPID:pve1:1', {}))).toBeUndefined();
      expect(shellMenuItem(terminal, vm('stopped'))).toMatchObject({ id: 'shell', disabled: 'The guest is not running.' });
    });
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

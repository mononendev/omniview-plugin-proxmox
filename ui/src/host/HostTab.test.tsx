import * as runtime from '@omniviewdev/runtime/ui/v2';
import { act, render, screen } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { RESOURCE_KEYS } from '../constants';
import { entryOf } from '../kinds/testing';

import { HostTab } from './HostTab';
import { drivesOf, processesOf } from './model';

vi.mock('@omniviewdev/runtime/ui/v2', async (load) => ({ ...(await load<typeof runtime>()), callAction: vi.fn() }));

const node = entryOf(RESOURCE_KEYS.node, 'node/pve1', { node: 'pve1', status: 'online' });
const vm = entryOf(RESOURCE_KEYS.virtualMachine, 'qemu/300', { node: 'pve1', vmid: 300, status: 'running' });
const answer = (value: unknown) => runtime.jsonToValue(value as Parameters<typeof runtime.jsonToValue>[0]);
const calls = () => vi.mocked(runtime.callAction).mock.calls.map(([options]) => options.request.action);
const settle = () => act(async () => {});

beforeEach(() => {
  vi.mocked(runtime.callAction).mockReset();
});

describe('the Host tab', () => {
  it('reads the node processes once, with their guest, and hides command lines without the opt-in', async () => {
    vi.mocked(runtime.callAction).mockResolvedValue(
      answer({ available: true, commandLines: false, processes: [{ id: '3843:5443', pid: 3843, name: 'kvm', user: '0', guest: { id: 'qemu/300', type: 'qemu', vmid: 300 } }] }),
    );
    render(<HostTab entry={node} />);
    await settle();
    expect(calls()).toEqual(['host-processes']);
    expect(screen.getByText('qemu/300')).toBeInTheDocument();
    expect(screen.getByText(/Command lines are hidden/)).toBeInTheDocument();
    expect(screen.queryByText('Command line')).not.toBeInTheDocument();
  });

  it('reads the guest Host view and says when the broker is off', async () => {
    vi.mocked(runtime.callAction).mockResolvedValue(answer({ available: false, broker: { state: 'off' }, failure: { title: 'Broker not enabled', message: 'm', suggestion: 's' } }));
    render(<HostTab entry={vm} />);
    await settle();
    expect(calls()).toEqual(['host-view']);
    expect(screen.getByText(/Set broker: \{enabled: true\}/)).toBeInTheDocument();
  });
});

describe('the host model', () => {
  it('keeps a missing guest missing and names a drive slot by its label', () => {
    expect(processesOf([{ id: '1:2', pid: 1, name: 'systemd' }])[0]?.guest).toBeUndefined();
    const [drive] = drivesOf([{ name: 'sda', drive: { model: 'X', serial: 'S1' }, slot: { shelf: 'LSI 500a', label: 'Slot 04', fault: true } }]);
    expect(drive).toMatchObject({ drive: 'X S1', shelf: 'LSI 500a', slot: 'Slot 04', fault: true });
  });
});

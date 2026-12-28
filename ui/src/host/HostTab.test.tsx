import * as runtime from '@omniviewdev/runtime/ui/v2';
import { act, fireEvent, render, screen } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { RESOURCE_KEYS } from '../constants';
import { entryOf } from '../kinds/testing';

import { HostTab } from './HostTab';
import { drivesOf, processesOf, socketsOf } from './model';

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

  it('shows "Reading…" when the view changes, never the previous view’s rows', async () => {
    const services = Promise.withResolvers<runtime.Value>();
    vi.mocked(runtime.callAction).mockImplementation(async ({ request }) => {
      if (request.action === 'host-services') return services.promise;
      return answer({ available: true, processes: [{ id: '1:2', pid: 1, name: 'systemd', user: '0' }], shown: 1, matched: 1 });
    });
    render(<HostTab entry={node} />);
    await settle();
    expect(screen.getByText('systemd')).toBeInTheDocument();
    await act(async () => screen.getByRole('radio', { name: 'Services' }).click());
    expect(screen.queryByText('systemd')).not.toBeInTheDocument();
    expect(screen.getByText(/Reading from the node/)).toBeInTheDocument();
    await act(async () => services.resolve(answer({ available: true, services: [{ name: 'ssh.service', active: 'active', sub: 'running' }], shown: 1, matched: 1 })));
    expect(screen.getByText('ssh.service')).toBeInTheDocument();
  });

  it('says how many of how many it shows, and sends the filters before the cut', async () => {
    vi.mocked(runtime.callAction).mockResolvedValue(answer({ available: true, processes: [{ id: '1:2', pid: 1, name: 'worker', user: '0', cpuCores: 0.5 }], shown: 2000, matched: 30412 }));
    render(<HostTab entry={node} />);
    await settle();
    expect(screen.getByText(/Showing 2,000 of 30,412 processes, those using the most CPU first, then the most memory/)).toBeInTheDocument();
    expect(screen.getByText('0.50')).toBeInTheDocument();
    // The broker measures over at least 250 ms, not a fixed second: the text names no interval it cannot know.
    expect(screen.getByText(/CPU cores is what a process used recently/)).toBeInTheDocument();
    expect(screen.queryByText(/over 1 s/)).not.toBeInTheDocument();
    expect(screen.queryByText(/could not read/)).not.toBeInTheDocument();
    await act(async () => {
      fireEvent.change(screen.getByRole('searchbox', { name: 'Filter by name' }), { target: { value: 'ssh' } });
      fireEvent.change(screen.getByRole('textbox', { name: 'Guest' }), { target: { value: 'lxc/201' } });
    });
    await act(async () => screen.getByRole('button', { name: 'Apply' }).click());
    const last = vi.mocked(runtime.callAction).mock.calls.at(-1)?.[0].request;
    expect(last?.action).toBe('host-processes');
    expect(runtime.valueToJSON(last?.input as runtime.Value)).toEqual({ name: 'ssh', guest: 'lxc/201' });
  });

  it('names a socket’s guest and the owners it leaves out', () => {
    const [socket] = socketsOf([{ id: 's', local: '0.0.0.0:22', remote: '0.0.0.0:0', state: 'LISTEN', owners: [{ pid: 7, name: 'sshd', guest: 'lxc/201' }], moreOwners: 12 }]);
    expect(socket).toMatchObject({ owners: [{ pid: 7, name: 'sshd', guest: 'lxc/201' }], moreOwners: 12 });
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

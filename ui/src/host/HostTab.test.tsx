import * as runtime from '@omniviewdev/runtime/ui/v2';
import { act, fireEvent, render, screen } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { RESOURCE_KEYS } from '../constants';
import { announceBrokerChange } from '../broker/events';
import { entryOf } from '../kinds/testing';

import { HostTab, START_POLL_MS } from './HostTab';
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

describe('the Host tab while the broker starts', () => {
  it('shows the upload, asks again every 2 s while it goes on, and then shows the rows', async () => {
    vi.useFakeTimers();
    let sent = 0;
    vi.mocked(runtime.callAction).mockImplementation(async () => {
      sent += 1_240_000;
      return sent < 6_200_000
        ? answer({ available: false, broker: { state: 'starting', phase: 'uploading', bytesSent: sent, bytesTotal: 6_200_000, secondsLeft: 8 } })
        : answer({ available: true, shown: 1, matched: 1, processes: [{ id: '1:2', pid: 1, name: 'systemd', user: '0' }], broker: { state: 'ready', kept: { state: 'kept', version: 'v0.4.0', size: 15_823_008 } } });
    });
    render(<HostTab entry={node} />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(screen.getAllByText('Uploading the broker: 1.2 of 6.2 MB, about 8 s left').length).toBeGreaterThan(0);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(START_POLL_MS);
    });
    expect(screen.getAllByText('Uploading the broker: 2.5 of 6.2 MB, about 8 s left').length).toBeGreaterThan(0);
    for (let i = 0; i < 5; i++) {
      await act(async () => {
        await vi.advanceTimersByTimeAsync(START_POLL_MS);
      });
    }
    expect(screen.getByText('systemd')).toBeInTheDocument();
    expect(screen.getByText('Broker kept on the node: v0.4.0, 15.8 MB')).toBeInTheDocument();
    expect(calls()).toEqual(['host-processes', 'host-processes', 'host-processes', 'host-processes', 'host-processes']);
    for (let i = 0; i < 20; i++) {
      await act(async () => {
        await vi.advanceTimersByTimeAsync(START_POLL_MS);
      });
    }
    expect(calls().length).toBe(5);
    vi.useRealTimers();
  });

  it('does not ask again after the person canceled, and asks the backend to start only when they say so', async () => {
    vi.useFakeTimers();
    vi.mocked(runtime.callAction).mockResolvedValue(answer({ available: false, broker: { state: 'idle', canceled: true } }));
    render(<HostTab entry={node} />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(START_POLL_MS * 10);
    });
    expect(calls()).toEqual(['host-processes']);
    expect(screen.getByText(/Nothing starts it again until you ask/)).toBeInTheDocument();
    vi.useRealTimers();
  });

  it('shows the upload on a guest page at once, with no click, and nothing that reads like a failure', async () => {
    vi.mocked(runtime.callAction).mockResolvedValue(answer({ available: false, broker: { state: 'starting', phase: 'uploading', bytesSent: 1_240_000, bytesTotal: 6_200_000, secondsLeft: 40 } }));
    render(<HostTab entry={vm} />);
    await settle();
    expect(screen.getAllByText('Uploading the broker: 1.2 of 6.2 MB, about 40 s left').length).toBeGreaterThan(0);
    expect(screen.getByRole('button', { name: 'Cancel the broker upload' })).toBeInTheDocument();
    expect(screen.queryByText(/No host view|not available|no data|did not start/i)).not.toBeInTheDocument();
  });

  it('reads again when a removal from the node was announced, so that it does not keep saying "kept"', async () => {
    vi.mocked(runtime.callAction)
      .mockResolvedValueOnce(answer({ available: true, shown: 0, matched: 0, processes: [], broker: { state: 'ready', kept: { state: 'kept', version: 'v0.4.0', size: 15_823_008 } } }))
      .mockResolvedValue(answer({ available: false, broker: { state: 'idle', canceled: true, stopped: 'removed', kept: { state: 'none' } } }));
    render(<HostTab entry={node} />);
    await settle();
    expect(screen.getByText('Broker kept on the node: v0.4.0, 15.8 MB')).toBeInTheDocument();
    await act(async () => {
      announceBrokerChange({ connection: 'east', node: 'pve1' });
    });
    await settle();
    expect(screen.queryByText(/Broker kept on the node/)).not.toBeInTheDocument();
    expect(screen.getByText('You removed it from the node. Nothing starts it again until you ask.')).toBeInTheDocument();
  });

  it('says that the copy stays because others use it, in the words of both plugins', async () => {
    vi.mocked(runtime.callAction).mockResolvedValue(answer({ available: false, broker: { state: 'idle', canceled: true, stopped: 'removed', usedByOthers: true, kept: { state: 'kept', version: 'v0.4.0', size: 1 } } }));
    render(<HostTab entry={node} />);
    await settle();
    expect(screen.getByText(/This plugin no longer uses the copy on the node\. It stays, because another program or computer uses it\./)).toBeInTheDocument();
    expect(screen.queryByText(/Broker kept on the node/)).not.toBeInTheDocument();
    expect(screen.queryByText(/You removed it/)).not.toBeInTheDocument();
  });

  it('keeps the last known state of an upload when a question gets no answer, says for how long, and goes on when the link is back', async () => {
    vi.useFakeTimers();
    let broken = false;
    vi.mocked(runtime.callAction).mockImplementation(async () => {
      if (broken) throw new Error('The operation exceeded its deadline.');
      return answer({ available: false, broker: { state: 'starting', phase: 'uploading', bytesSent: 2_200_000, bytesTotal: 6_400_000 } });
    });
    render(<HostTab entry={node} />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    broken = true;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(START_POLL_MS * 11);
    });
    expect(screen.getAllByText(/Uploading the broker: 2\.2 of 6\.4 MB; no answer from the node for \d+ s/).length).toBeGreaterThan(0);
    expect(screen.queryByText('The operation exceeded its deadline.')).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Cancel the broker upload' })).toBeInTheDocument();
    broken = false;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(START_POLL_MS * 2);
    });
    expect(screen.queryByText(/no answer from the node/)).not.toBeInTheDocument();
    vi.useRealTimers();
  });

  it('asks again when the time comes that the backend promised to try again, so that the promise is true', async () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date('2026-12-31T09:00:00Z'));
    vi.mocked(runtime.callAction)
      .mockResolvedValueOnce(answer({ available: false, broker: { state: 'failed', retryAt: '2026-12-31T09:00:30Z' }, failure: { title: 'Connection lost', message: 'The connection to pve1 was lost.', suggestion: 'Try again.' } }))
      .mockResolvedValue(answer({ available: true, shown: 1, matched: 1, processes: [{ id: '1:2', pid: 1, name: 'systemd', user: '0' }] }));
    render(<HostTab entry={node} />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(calls()).toEqual(['host-processes']);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(29_000);
    });
    expect(calls()).toEqual(['host-processes']);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(3_000);
    });
    expect(calls()).toEqual(['host-processes', 'host-processes']);
    expect(screen.getByText('systemd')).toBeInTheDocument();
    vi.useRealTimers();
  });

  it('ignores the removal of another node', async () => {
    vi.mocked(runtime.callAction).mockResolvedValue(answer({ available: true, shown: 0, matched: 0, processes: [] }));
    render(<HostTab entry={node} />);
    await settle();
    await act(async () => announceBrokerChange({ connection: 'east', node: 'pve2' }));
    expect(calls()).toEqual(['host-processes']);
  });

  it('says that it is not known if the copy was removed, and keeps the broker stopped', async () => {
    vi.mocked(runtime.callAction).mockResolvedValue(answer({ available: false, broker: { state: 'idle', canceled: true, stopped: 'removal_unknown', kept: { state: 'unknown' } } }));
    render(<HostTab entry={node} />);
    await settle();
    expect(screen.getByText(/It is not known if the copy was removed from the node/)).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Try again' })).toBeInTheDocument();
  });

  // A failure as the host hands it to a page: its own class and code, and the plugin's sentence as the detail.
  const failure = (code: string, detail: string, klass: string) => Object.assign(new Error(detail), { type: 'about:blank', title: code, status: 500, detail, code, class: klass });

  it('says what is wrong in the plugin’s words, asks again by itself with growing pauses, recovers, and has Try again', async () => {
    vi.useFakeTimers();
    const sentence = 'The plugin asks Proxmox VE on which node a guest runs before it reads the node’s broker. Proxmox VE could not be reached (network error: the link may be down).';
    let up = false;
    vi.mocked(runtime.callAction).mockImplementation(async () => {
      if (!up) throw failure('UNAVAILABLE', sentence, 'offline');
      return answer({ available: true, shown: 1, matched: 1, processes: [{ id: '1:2', pid: 1, name: 'systemd', user: '0' }] });
    });
    render(<HostTab entry={vm} />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(screen.getByText(new RegExp(sentence.slice(0, 60)))).toBeInTheDocument();
    expect(screen.queryByText(/provider could not complete/)).not.toBeInTheDocument();
    expect(screen.getByText(/It is asked again by itself/)).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Try again' })).toBeInTheDocument();
    // Pauses of 2, 4, 8 s: asked at 2 s, 6 s, 14 s.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(2_000);
    });
    expect(calls().length).toBe(2);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(3_900);
    });
    expect(calls().length).toBe(2);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(200);
    });
    expect(calls().length).toBe(3);
    up = true;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(8_100);
    });
    expect(screen.getByText('systemd')).toBeInTheDocument();
    vi.useRealTimers();
  });

  it('does not ask again after a refusal, and says why with a button', async () => {
    vi.useFakeTimers();
    vi.mocked(runtime.callAction).mockRejectedValue(failure('FORBIDDEN', 'The API token may not read this (HTTP 403). Grant it at least PVEAuditor on /.', 'denied'));
    render(<HostTab entry={vm} />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(START_POLL_MS * 40);
    });
    expect(calls()).toEqual(['host-view']);
    expect(screen.getByText(/PVEAuditor/)).toBeInTheDocument();
    expect(screen.queryByText(/asked again by itself/)).not.toBeInTheDocument();
    await act(async () => screen.getByRole('button', { name: 'Try again' }).click());
    expect(calls()).toEqual(['host-view', 'host-view']);
    vi.useRealTimers();
  });

  it('does not show the time left while the node gives no answer', async () => {
    vi.useFakeTimers();
    let broken = false;
    vi.mocked(runtime.callAction).mockImplementation(async () => {
      if (broken) throw failure('TIMEOUT', 'The operation exceeded its deadline.', 'offline');
      return answer({ available: false, broker: { state: 'starting', phase: 'uploading', bytesSent: 2_200_000, bytesTotal: 6_400_000, secondsLeft: 120 } });
    });
    render(<HostTab entry={node} />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(screen.getAllByText('Uploading the broker: 2.2 of 6.4 MB, about 2 min left').length).toBeGreaterThan(0);
    broken = true;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(START_POLL_MS * 2);
    });
    expect(screen.queryByText(/min left|s left/)).not.toBeInTheDocument();
    expect(screen.getAllByText(/Uploading the broker: 2\.2 of 6\.4 MB; no answer from the node for \d+ s/).length).toBeGreaterThan(0);
    vi.useRealTimers();
  });
});

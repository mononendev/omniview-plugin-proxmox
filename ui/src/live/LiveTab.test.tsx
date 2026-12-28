import * as runtime from '@omniviewdev/runtime/ui/v2';
import { act, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { RESOURCE_KEYS } from '../constants';
import { entryOf } from '../kinds/testing';

import { LiveTab, POLL_MS } from './LiveTab';

vi.mock('@omniviewdev/runtime/ui/v2', async (load) => ({ ...(await load<typeof runtime>()), callAction: vi.fn() }));

const node = entryOf(RESOURCE_KEYS.node, 'node/pve1', { node: 'pve1', status: 'online' });
const vm = entryOf(RESOURCE_KEYS.virtualMachine, 'qemu/300', { node: 'pve1', vmid: 300, status: 'running' });
const answer = (value: unknown) => runtime.jsonToValue(value as Parameters<typeof runtime.jsonToValue>[0]);
const calls = () => vi.mocked(runtime.callAction).mock.calls.map(([options]) => options.request.action);

beforeEach(() => {
  vi.useFakeTimers();
  vi.mocked(runtime.callAction).mockReset();
});
afterEach(() => {
  vi.useRealTimers();
});

describe('the Live tab', () => {
  it('polls the live action every 2 s and shows the node values', async () => {
    vi.mocked(runtime.callAction).mockResolvedValue(
      answer({ available: true, instance: 'a', time: '2026-12-27T17:00:00Z', cpu: { used: 0.5 }, memory: { totalBytes: 1024, availableBytes: 512 }, pressure: {}, disks: [{ name: 'sda' }], network: [] }),
    );
    render(<LiveTab entry={node} />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(screen.getByText('50%')).toBeInTheDocument();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(POLL_MS);
    });
    expect(calls()).toEqual(['live', 'live']);
  });

  it('stops when the broker is off and says how to turn it on', async () => {
    vi.mocked(runtime.callAction).mockResolvedValue(answer({ available: false, broker: { state: 'off' }, failure: { title: 'Broker not enabled', message: 'm', suggestion: 's' } }));
    render(<LiveTab entry={vm} />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(POLL_MS * 3);
    });
    expect(calls()).toEqual(['live']);
    expect(screen.getByText(/Set broker: \{enabled: true\}/)).toBeInTheDocument();
  });

  it('keeps polling after a failed start and shows its reason', async () => {
    vi.mocked(runtime.callAction).mockResolvedValue(answer({ available: false, broker: { state: 'failed' }, failure: { title: 'Broker did not start', message: 'Starting the broker failed.', suggestion: 'Check /tmp.' } }));
    render(<LiveTab entry={vm} />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(POLL_MS);
    });
    expect(calls()).toEqual(['live', 'live']);
    expect(screen.getByText('Starting the broker failed. Check /tmp.')).toBeInTheDocument();
  });
});

describe('a start that waits for the person', () => {
  it('stops polling, and Try again asks broker-retry and polls anew', async () => {
    vi.mocked(runtime.callAction).mockImplementation(async ({ request }) =>
      request.action === 'broker-retry'
        ? answer({ broker: { state: 'idle' } })
        : answer({ available: false, broker: { state: 'failed', needsRetry: true }, failure: { title: 'Login refused', message: 'The node refused the key.' } }),
    );
    render(<LiveTab entry={vm} />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(POLL_MS * 3);
    });
    expect(calls()).toEqual(['live']);
    expect(screen.getByText(/not tried again until you ask/)).toBeInTheDocument();
    await act(async () => {
      screen.getByRole('button', { name: /Try again/ }).click();
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(calls()).toEqual(['live', 'broker-retry', 'live']);
  });
});

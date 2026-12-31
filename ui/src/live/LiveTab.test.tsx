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
  vi.restoreAllMocks();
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

  const uploading = (sent: number) =>
    answer({ available: false, broker: { state: 'starting', phase: 'uploading', bytesSent: sent, bytesTotal: 6_200_000, secondsLeft: Math.round((6_200_000 - sent) / 62_000) } });

  it('shows the progress of an upload that takes minutes, keeps asking while it goes on, also hidden, and then shows the values', async () => {
    let sent = 0;
    let visible: DocumentVisibilityState = 'visible';
    vi.spyOn(document, 'visibilityState', 'get').mockImplementation(() => visible);
    vi.mocked(runtime.callAction).mockImplementation(async () => {
      sent = Math.min(sent + 124_000, 6_200_000);
      return sent < 6_200_000 ? uploading(sent) : answer({ available: true, instance: 'a', time: '2026-12-27T17:00:00Z', cpu: { used: 0.5 }, memory: {}, pressure: {}, disks: [], network: [] });
    });
    render(<LiveTab entry={node} />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(screen.getByText('Uploading the broker: 0.1 of 6.2 MB, about 2 min left', { selector: '[role=status], [role=status] *' })).toBeInTheDocument();
    // An upload of 100 s: a minute of it with the window hidden; the page does not stop asking for a start that goes on.
    visible = 'hidden';
    await act(async () => {
      await vi.advanceTimersByTimeAsync(POLL_MS * 30);
    });
    expect(calls().length).toBe(31);
    visible = 'visible';
    await act(async () => {
      await vi.advanceTimersByTimeAsync(POLL_MS * 30);
    });
    expect(screen.getByText('50%')).toBeInTheDocument();
  });

  it('cancels the start when a person asks, and does not ask again before they say so', async () => {
    vi.mocked(runtime.callAction).mockResolvedValue(uploading(1_000_000));
    render(<LiveTab entry={node} />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    vi.mocked(runtime.callAction).mockImplementation(async ({ request }) => {
      if (request.action === 'broker-cancel') return answer({ broker: { state: 'idle', canceled: true } });
      return answer({ available: false, broker: { state: 'idle', canceled: true } });
    });
    await act(async () => screen.getByRole('button', { name: 'Cancel the broker upload' }).click());
    await act(async () => {
      await vi.advanceTimersByTimeAsync(POLL_MS * 10);
    });
    expect(calls()).toEqual(['live', 'broker-cancel', 'live']);
    expect(screen.getByText(/Nothing starts it again until you ask/)).toBeInTheDocument();
    await act(async () => screen.getByRole('button', { name: 'Try again' }).click());
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(calls().slice(-2)).toEqual(['broker-retry', 'live']);
  });

  it('shows the reason of a failed upload as the library worded it, and waits for the person after two', async () => {
    const reason = 'No byte of the broker arrived on pve1 for 30 s; 2.1 of 6.2 MB were sent in 3 min.';
    vi.mocked(runtime.callAction).mockImplementation(async ({ request }) => {
      if (request.action === 'broker-retry') return answer({ broker: { state: 'idle' } });
      return answer({ available: false, broker: { state: 'failed', needsRetry: true }, failure: { title: 'Broker upload stalled', message: reason, suggestion: 'Check the link.' } });
    });
    render(<LiveTab entry={node} />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(POLL_MS * 10);
    });
    expect(calls()).toEqual(['live']);
    expect(screen.getByText(`${reason} Check the link. This would fail again the same way: it is not tried again until you ask.`)).toBeInTheDocument();
    await act(async () => screen.getByRole('button', { name: 'Try again' }).click());
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(calls()).toEqual(['live', 'broker-retry', 'live']);
  });

  it('shows what the node keeps of the broker above the values', async () => {
    vi.mocked(runtime.callAction).mockResolvedValue(
      answer({ available: true, instance: 'a', time: '2026-12-27T17:00:00Z', cpu: { used: 0.5 }, memory: {}, pressure: {}, disks: [], network: [], broker: { state: 'ready', kept: { state: 'kept', version: 'v0.4.0', size: 15_823_008 } } }),
    );
    render(<LiveTab entry={node} />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(screen.getByText('Broker kept on the node: v0.4.0, 15.8 MB')).toBeInTheDocument();
  });

  it('names the node in the cancel of a guest page, so that it needs no answer of the API, and says when a removal stopped the broker', async () => {
    vi.mocked(runtime.callAction).mockResolvedValue(uploading(1_000_000));
    render(<LiveTab entry={vm} />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    await act(async () => screen.getByRole('button', { name: 'Cancel the broker upload' }).click());
    const cancel = vi.mocked(runtime.callAction).mock.calls.map(([options]) => options.request).find((request) => request.action === 'broker-cancel');
    expect(runtime.valueToJSON(cancel!.input)).toEqual({ node: 'pve1' });
  });

  it('says that you removed the broker, and not that you canceled, after a removal', async () => {
    vi.mocked(runtime.callAction).mockResolvedValue(answer({ available: false, broker: { state: 'idle', canceled: true, stopped: 'removed' } }));
    render(<LiveTab entry={node} />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(screen.getByText('You removed it from the node. Nothing starts it again until you ask.')).toBeInTheDocument();
  });

  it('shows the upload at once on a node page with nothing that reads like a failure', async () => {
    vi.mocked(runtime.callAction).mockResolvedValue(uploading(1_240_000));
    render(<LiveTab entry={node} />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(screen.getAllByText(/Uploading the broker: 1\.2 of 6\.2 MB/).length).toBeGreaterThan(0);
    expect(screen.queryByText(/No live values|not available|no data|did not start/i)).not.toBeInTheDocument();
  });

  it('does not say "Broker kept on the node" beside the sentence that the copy stays for others', async () => {
    vi.mocked(runtime.callAction).mockResolvedValue(answer({ available: false, broker: { state: 'idle', canceled: true, stopped: 'removed', usedByOthers: true, kept: { state: 'kept', version: 'v0.4.0', size: 1 } } }));
    render(<LiveTab entry={node} />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(screen.getByText(/It stays, because another program or computer uses it\./)).toBeInTheDocument();
    expect(screen.queryByText(/Broker kept on the node/)).not.toBeInTheDocument();
  });

  const failure = (code: string, detail: string, klass: string) => Object.assign(new Error(detail), { type: 'about:blank', title: code, status: 500, detail, code, class: klass });

  it('asks again by itself after a failure that passes, with growing pauses, says why, and recovers', async () => {
    let up = false;
    vi.mocked(runtime.callAction).mockImplementation(async () => {
      if (!up) throw failure('TIMEOUT', 'Proxmox VE did not answer in time (the link may be down or slow).', 'offline');
      return answer({ available: true, instance: 'a', time: '2026-12-27T17:00:00Z', cpu: { used: 0.5 }, memory: {}, pressure: {}, disks: [], network: [] });
    });
    render(<LiveTab entry={node} />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(screen.getByText(/did not answer in time \(the link may be down or slow\)\. It is asked again by itself/)).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Try again' })).toBeInTheDocument();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(2_000 + 4_000);
    });
    expect(calls().length).toBe(3);
    up = true;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(8_100);
    });
    expect(screen.getByText('50%')).toBeInTheDocument();
  });

  it('does not ask again after a refusal', async () => {
    vi.mocked(runtime.callAction).mockRejectedValue(failure('NOT_FOUND', 'Proxmox VE does not list this guest any more.', 'invalid'));
    render(<LiveTab entry={vm} />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(POLL_MS * 40);
    });
    expect(calls()).toEqual(['live']);
    expect(screen.getByText('Proxmox VE does not list this guest any more.')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Try again' })).toBeInTheDocument();
  });

  // The three rules of the retry, each pinned: a code of refusal without a class, a class of refusal without a code,
  // and the longest pause.
  it('treats a FORBIDDEN code as a refusal even when the host names no class', async () => {
    vi.mocked(runtime.callAction).mockRejectedValue(Object.assign(new Error('x'), { type: 'about:blank', title: 'f', status: 403, detail: 'The API token may not read this.', code: 'FORBIDDEN' }));
    render(<LiveTab entry={vm} />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(POLL_MS * 40);
    });
    expect(calls()).toEqual(['live']);
  });

  it('treats the class denied as a refusal even without a code of the plugin', async () => {
    vi.mocked(runtime.callAction).mockRejectedValue(Object.assign(new Error('x'), { type: 'about:blank', title: 'f', status: 403, detail: 'The person may not read this.', class: 'denied' }));
    render(<LiveTab entry={vm} />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(POLL_MS * 40);
    });
    expect(calls()).toEqual(['live']);
  });

  it('never waits more than a minute between two questions', async () => {
    vi.mocked(runtime.callAction).mockRejectedValue(Object.assign(new Error('x'), { type: 'about:blank', title: 'f', status: 503, detail: 'Proxmox VE is busy.', code: 'UNAVAILABLE', class: 'offline' }));
    render(<LiveTab entry={vm} />);
    // Asked at 0, 2, 6, 14, 30, 62 s; the next pause is 64 s, so 60 s: asked at 122 s.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(62_000);
    });
    expect(calls().length).toBe(6);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(60_500);
    });
    expect(calls().length).toBe(7);
  });
});

import * as runtime from '@omniviewdev/runtime/ui/v2';
import { act, render, screen } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { RESOURCE_KEYS } from '../constants';
import { entryOf } from '../kinds/testing';

import { MetricsTab } from './MetricsTab';

// The tab reads the backend's signals through the host's `useSignalQuery`, the hook that the host's `ui/v2` contract serves (0.37 took the finite metric hooks out of it). The host's answers are faked here, by signal.

vi.mock('@omniviewdev/runtime/ui/v2', async (load) => ({ ...(await load<typeof runtime>()), useSignalQuery: vi.fn() }));

type Result = runtime.SignalResult;
type Options = runtime.SignalQueryOptions;

const node = entryOf(RESOURCE_KEYS.node, 'node/pve1', { node: 'pve1', status: 'online' });
const vm = entryOf(RESOURCE_KEYS.virtualMachine, 'qemu/300', { node: 'pve1', vmid: 300, status: 'running' });

const MINUTE_US = 60_000_000;
const NOW_US = Date.UTC(2026, 11, 28, 12) * 1000;

const value = (number: number): Result => ({ status: 'ok', message: undefined, series: [{ labels: [], unit: undefined, display: undefined, times: [NOW_US - MINUTE_US], values: [number] }], truncated: false });
const trend = (...values: (number | null)[]): Result => ({
  status: 'ok',
  message: undefined,
  series: [{ labels: [], unit: undefined, display: undefined, times: values.map((_, at) => NOW_US - (values.length - at) * MINUTE_US), values }],
  truncated: false,
});
const none = (status: Result['status']): Result => ({ status, message: undefined, series: [], truncated: false });

/** What the host answers: the current results, the history results, and the rest of a query. */
let answers: { now: Record<string, Result>; history: Record<string, Result>; query?: Partial<runtime.SignalQuery> };

function fakeQuery(options: Options): runtime.SignalQuery {
  const results = options.window === undefined ? answers.now : answers.history;
  return {
    phase: 'ready',
    error: undefined,
    stale: false,
    off: false,
    resultOf: (_subject, signal) => results[signal],
    lastOf: () => undefined,
    refresh: vi.fn(),
    ...answers.query,
  };
}

const asked = () => vi.mocked(runtime.useSignalQuery).mock.calls.map(([options]) => options);
const lastAsked = (windowed: boolean) => asked().filter((options) => (options.window !== undefined) === windowed).at(-1);

beforeEach(() => {
  vi.mocked(runtime.useSignalQuery).mockReset();
  vi.mocked(runtime.useSignalQuery).mockImplementation(fakeQuery);
  answers = {
    now: { cpu: value(0.37), iowait: value(0.01), memory: value(1024 ** 3), memory_total: value(4 * 1024 ** 3), rootfs: value(10), rootfs_total: value(100), net_in: value(10), net_out: value(20), load: value(1.5) },
    history: { cpu: trend(0.1, null, 0.3), iowait: trend(0, 0, 0.01), memory: trend(1, 2, 3), memory_total: trend(4, 4, 4), net_in: trend(1, 2, 3), net_out: trend(1, 2, 3), load: trend(1, 1.5, 2) },
  };
});

describe('the Metrics tab', () => {
  it('asks the host for the signals of the record itself: now every minute, and the last hour on the minute grid', () => {
    render(<MetricsTab entry={node} />);
    const current = lastAsked(false);
    expect(current?.subjects).toEqual([{ route: { connection: 'east' }, reference: { address: node.record.record.reference.address } }]);
    expect(current?.signals).toEqual(['cpu', 'iowait', 'memory', 'memory_total', 'rootfs', 'rootfs_total', 'net_in', 'net_out', 'load']);
    expect(current?.intervalMs).toBe(60_000);
    expect(lastAsked(true)?.window).toEqual({ range: { durationMs: 3_600_000, stepMs: 60_000 } });
  });

  it('shows the current figures and draws the history', () => {
    render(<MetricsTab entry={node} />);
    expect(screen.getByText('37%')).toBeInTheDocument();
    expect(screen.getByText('1.50')).toBeInTheDocument();
    expect(screen.queryByText(/No history/)).not.toBeInTheDocument();
    expect(screen.queryByText(/have no value/)).not.toBeInTheDocument();
  });

  it('reads a day on the 30-minute grid and a week on the 3-hour grid', async () => {
    render(<MetricsTab entry={vm} />);
    expect(lastAsked(true)?.signals).toEqual(['cpu', 'memory', 'memory_total', 'net_in', 'net_out', 'disk_read', 'disk_write']);
    await act(async () => screen.getByRole('radio', { name: '1 day' }).click());
    expect(lastAsked(true)?.window).toEqual({ range: { durationMs: 86_400_000, stepMs: 1_800_000 } });
    await act(async () => screen.getByRole('radio', { name: '1 week' }).click());
    expect(lastAsked(true)?.window).toEqual({ range: { durationMs: 604_800_000, stepMs: 10_800_000 } });
    expect(lastAsked(true)?.intervalMs).toBe(10_800_000);
  });

  it('says for each metric why it has no value, and never shows it as zero', () => {
    answers.now.memory = none('denied');
    answers.now.memory_total = none('denied');
    answers.now.load = none('missing');
    answers.history.memory = none('denied');
    answers.history.memory_total = none('denied');
    render(<MetricsTab entry={node} />);
    const notice = screen.getByText(/Memory used, Memory total: The API token may not read this node's metrics: it needs Sys\.Audit on \/nodes\/pve1\./);
    expect(notice).toHaveTextContent('Load: Proxmox VE has recorded no sample.');
    expect(screen.queryByText('0%')).not.toBeInTheDocument();
    // The notice above, and the Memory chart in place of its lines.
    expect(screen.getByText("The API token may not read this node's metrics: it needs Sys.Audit on /nodes/pve1.")).toBeInTheDocument();
  });

  it('names the guest privilege for a guest', () => {
    answers.now = { ...answers.now, cpu: none('denied') };
    render(<MetricsTab entry={vm} />);
    expect(screen.getByText(/CPU: The API token may not read this guest's metrics: it needs VM\.Audit on \/vms\/300\./)).toBeInTheDocument();
  });

  it('says when the host could not read the signals at all', () => {
    answers.query = { phase: 'error', error: { type: 'omniview:signals/ended', title: 'Signals not read', status: 500, detail: 'The host stopped reading these signals.' } };
    render(<MetricsTab entry={node} />);
    expect(screen.getByText('The host stopped reading these signals.')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Retry' })).toBeInTheDocument();
  });

  it('shows the last values read while live metrics are off', () => {
    const last = answers.now;
    answers.query = { off: true, resultOf: () => undefined, lastOf: (_subject, signal) => (last[signal] === undefined ? undefined : { result: last[signal], readAt: 0, old: true }) };
    render(<MetricsTab entry={node} />);
    expect(screen.getByText('Live metrics are off')).toBeInTheDocument();
    expect(screen.getByText('37%')).toBeInTheDocument();
    expect(screen.getAllByText('Live metrics are off: the history is not read.').length).toBeGreaterThan(0);
  });
});

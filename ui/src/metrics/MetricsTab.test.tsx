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
  it('asks the host for the signals of the record itself: now and the last hour on the minute grid, every minute', () => {
    render(<MetricsTab entry={node} />);
    const current = lastAsked(false);
    expect(current?.subjects).toEqual([{ pluginId: 'proxmox', route: { connection: 'east' }, reference: node.record.record.reference }]);
    expect(current?.signals).toEqual(['cpu', 'iowait', 'memory', 'memory_total', 'rootfs', 'rootfs_total', 'net_in', 'net_out', 'load']);
    expect(current?.intervalMs).toBe(60_000);
    expect(lastAsked(true)?.window).toEqual({ range: { durationMs: 3_600_000, stepMs: 60_000 } });
    expect(lastAsked(true)?.intervalMs).toBe(60_000);
  });

  it('shows the current figures and draws the history', () => {
    render(<MetricsTab entry={node} />);
    expect(screen.getByText('37%')).toBeInTheDocument();
    expect(screen.getByText('1.50')).toBeInTheDocument();
    expect(screen.queryByText(/No history/)).not.toBeInTheDocument();
    expect(screen.queryByText(/could not be read/)).not.toBeInTheDocument();
  });

  it('reads a day on the 5-minute grid and a week on the 30-minute grid', async () => {
    render(<MetricsTab entry={vm} />);
    expect(lastAsked(true)?.signals).toEqual(['cpu', 'memory', 'memory_total', 'net_in', 'net_out', 'disk_read', 'disk_write']);
    await act(async () => screen.getByRole('radio', { name: '1 day' }).click());
    expect(lastAsked(true)?.window).toEqual({ range: { durationMs: 86_400_000, stepMs: 300_000 } });
    await act(async () => screen.getByRole('radio', { name: '1 week' }).click());
    expect(lastAsked(true)?.window).toEqual({ range: { durationMs: 604_800_000, stepMs: 1_800_000 } });
  });

  it('names the privilege the token lacks, and never shows a metric without a value as zero', () => {
    answers.now.cpu = none('denied');
    answers.now.memory = none('missing');
    answers.history.cpu = none('denied');
    render(<MetricsTab entry={node} />);
    expect(screen.getByText(/Sys\.Audit on this node/)).toBeInTheDocument();
    expect(screen.queryByText('0%')).not.toBeInTheDocument();
  });

  it('names the guest privilege for a guest', () => {
    answers.now = { ...answers.now, cpu: none('denied') };
    render(<MetricsTab entry={vm} />);
    expect(screen.getByText(/VM\.Audit on this guest/)).toBeInTheDocument();
  });

  it('says when the host could not read the signals at all', () => {
    answers.query = { phase: 'error', error: { type: 'omniview:signals/ended', title: 'Signals not read', status: 500, detail: 'The host stopped reading these signals.' } };
    render(<MetricsTab entry={node} />);
    expect(screen.getByText('The host stopped reading these signals.')).toBeInTheDocument();
  });

  it('says when live metrics are off', () => {
    answers.query = { off: true, resultOf: () => undefined };
    render(<MetricsTab entry={node} />);
    expect(screen.getByText('Live metrics are off.')).toBeInTheDocument();
    expect(screen.getAllByText('Not read while live metrics are off.').length).toBeGreaterThan(0);
  });
});

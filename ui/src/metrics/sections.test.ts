import type { SignalResult } from '@omniviewdev/runtime/ui/v2';
import { expect, it } from 'vitest';

import { RESOURCE_KEYS } from '../constants';

import { chartSeries, chartSpan, chartSpecs, currentValues, failureOf, type MetricResults } from './sections';

const result = (status: SignalResult['status'], points: ReadonlyArray<readonly [number, number | null]> = []): SignalResult => ({
  status,
  message: undefined,
  truncated: false,
  series: status === 'ok' ? [{ labels: [], unit: 'ratio', display: undefined, times: points.map(([time]) => time), values: points.map(([, value]) => value) }] : [],
});

const results = (entries: Record<string, SignalResult>): MetricResults => new Map(Object.entries(entries));
const minute = 60_000_000;

it('keeps a zero as a value and never makes one of a metric that has none', () => {
  const values = currentValues(results({ cpu: result('ok', [[minute, 0]]), memory: result('missing'), load: result('ok', [[minute, null]]) }));
  expect([...values]).toEqual([['cpu', 0]]);
});

it('draws the times in milliseconds, with a stopped guest as a gap', () => {
  const [cpu] = chartSpecs(RESOURCE_KEYS.virtualMachine);
  const past = results({ cpu: result('ok', [[minute, 0.5], [2 * minute, null], [3 * minute, 0.25]]) });
  expect(chartSeries(cpu!, past)[0]?.points).toEqual([
    { timeMs: 60_000, value: 0.5 },
    { timeMs: 120_000, value: null },
    { timeMs: 180_000, value: 0.25 },
  ]);
  expect(chartSpan(past, 120_000)).toEqual({ startMs: 60_000, endMs: 180_000 });
});

it('names the privilege that is missing, and says nothing of a metric without a sample', () => {
  expect(failureOf(RESOURCE_KEYS.node, results({ cpu: result('denied') }))).toContain('Sys.Audit');
  expect(failureOf(RESOURCE_KEYS.container, results({ cpu: result('denied') }))).toContain('VM.Audit');
  expect(failureOf(RESOURCE_KEYS.container, results({ cpu: result('missing') }))).toBeUndefined();
});

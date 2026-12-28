import { LineChart, Notice, SectionCard, SegmentedControl, Stack, StatStrip } from '@omniviewdev/kit';
import { useSignalQuery } from '@omniviewdev/runtime/ui/v2';
import { useMemo, useState } from 'react';

import type { Entry } from '../data/entries';

import { chartSeries, chartSpan, chartSpecs, currentValues, failureOf, metricIdsOf, metricSubject, RANGES, resultsOf, statItems, type RangeId } from './sections';

/** How often the current figures and the window of the history move forward. */
const REFRESH_MS = 60_000;

/**
 * The Metrics tab of a node, a virtual machine and a container: the current figures (read every minute) and the history over the last hour, day or week, from Proxmox's RRD. Both are the host's
 * reads of the backend's signals; nothing is drawn for a metric the host did not answer.
 */
export function MetricsTab({ entry }: { readonly entry: Entry }) {
  const [rangeId, setRangeId] = useState<RangeId>('1h');
  const range = RANGES.find((candidate) => candidate.value === rangeId) ?? RANGES[0];
  const subject = useMemo(() => metricSubject(entry), [entry]);
  const subjects = useMemo(() => [subject], [subject]);
  const signals = metricIdsOf(entry.type);
  const now = useSignalQuery({ subjects, signals, intervalMs: REFRESH_MS });
  const history = useSignalQuery({ subjects, signals, window: { range: { durationMs: range.durationMs, stepMs: range.stepMs } }, intervalMs: REFRESH_MS });
  const current = resultsOf(now, subject, signals);
  const past = resultsOf(history, subject, signals);
  const values = currentValues(current);
  const specs = useMemo(() => chartSpecs(entry.type), [entry.type]);
  const failure = now.error?.detail ?? history.error?.detail ?? failureOf(entry.type, current) ?? failureOf(entry.type, past);
  const span = chartSpan(past, range.durationMs);

  return (
    <Stack gap={12} pad={12}>
      {now.off ? <Notice tone="info">Live metrics are off.</Notice> : null}
      {failure === undefined ? null : <Notice tone="warning" title="Some metrics could not be read">{failure}</Notice>}
      <StatStrip label="Current" items={statItems(entry.type, values)} />
      <SegmentedControl label="Time range" options={RANGES.map(({ value, label }) => ({ value, label }))} value={rangeId} onValueChange={setRangeId} />
      {specs.map((spec) => {
        const series = chartSeries(spec, past);
        return (
          <SectionCard key={spec.id} title={spec.title} meta={`last ${range.label}`}>
            {series.length === 0 ? (
              <Notice tone="info">{history.off ? 'Not read while live metrics are off.' : history.phase === 'loading' ? 'Reading the history…' : 'No history for this metric.'}</Notice>
            ) : (
              <Stack pad={12}>
                <LineChart label={`${spec.title}, last ${range.label}`} series={series} format={spec.format} {...(spec.min === undefined ? {} : { min: spec.min })} {...(span === undefined ? {} : { range: span })} />
              </Stack>
            )}
          </SectionCard>
        );
      })}
    </Stack>
  );
}

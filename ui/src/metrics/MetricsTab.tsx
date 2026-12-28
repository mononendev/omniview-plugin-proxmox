import { Button, LineChart, Notice, SectionCard, SegmentedControl, Stack, StatStrip } from '@omniviewdev/kit';
import { useSignalQuery } from '@omniviewdev/runtime/ui/v2';
import { useMemo, useState } from 'react';

import type { Entry } from '../data/entries';

import {
  chartReason,
  chartSeries,
  chartSpecs,
  CURRENT_INTERVAL_MS,
  currentFigures,
  metricIdsOf,
  missingWords,
  pointsOf,
  RANGES,
  signalSubject,
  spanOf,
  statItems,
  type RangeId,
} from './sections';

/**
 * The Metrics tab of a node, a virtual machine and a container: the current figures (read every minute) and the history over the last hour, day or week, from Proxmox's RRD. Both are the backend's signals as the host reads
 * them (`useSignalQuery`): the host polls, shares and pauses the reads. Nothing is drawn for a metric the host did not answer, and each metric without a value says why.
 */
export function MetricsTab({ entry }: { readonly entry: Entry }) {
  const [rangeId, setRangeId] = useState<RangeId>('1h');
  const range = RANGES.find((candidate) => candidate.value === rangeId) ?? RANGES[0];
  const subject = useMemo(() => signalSubject(entry), [entry]);
  const subjects = useMemo(() => [subject], [subject]);
  const signals = metricIdsOf(entry.type);
  const now = useSignalQuery({ subjects, signals, intervalMs: CURRENT_INTERVAL_MS });
  const history = useSignalQuery({ subjects, signals, window: { range: { durationMs: range.durationMs, stepMs: range.stepMs } }, intervalMs: range.stepMs });
  const figures = currentFigures(now, subject, signals);
  const missing = missingWords(figures.missing, entry);
  const failure = now.error ?? history.error;
  const specs = useMemo(() => chartSpecs(entry.type), [entry.type]);
  const points = new Map(signals.map((id) => [id, pointsOf(history.resultOf(subject, id))]));
  const span = spanOf([...points.values()]);
  const empty = history.off ? 'Live metrics are off: the history is not read.' : history.phase === 'ready' || history.phase === 'error' ? 'No history for this metric.' : 'Reading the history…';
  const readAgain = () => {
    now.refresh();
    history.refresh();
  };

  return (
    <Stack gap={12} pad={12}>
      {failure === undefined ? null : (
        <Notice tone="warning" title="Metrics not read" actions={<Button size="compact" onClick={readAgain}>Retry</Button>}>
          {failure.detail || failure.title}
        </Notice>
      )}
      {now.off ? (
        <Notice title="Live metrics are off" actions={<Button size="compact" onClick={readAgain}>Read now</Button>}>
          The figures are the last this window read.
        </Notice>
      ) : null}
      {missing === undefined ? null : <Notice tone="warning" title="Some metrics have no value">{missing}</Notice>}
      <StatStrip label="Current" items={statItems(entry.type, figures.values)} />
      <SegmentedControl label="Time range" options={RANGES.map(({ value, label }) => ({ value, label }))} value={rangeId} onValueChange={setRangeId} />
      {specs.map((spec) => {
        const series = chartSeries(spec, (metric) => points.get(metric) ?? []);
        const reason = chartReason(spec, (metric) => history.resultOf(subject, metric), entry);
        return (
          <SectionCard key={spec.id} title={spec.title} meta={`last ${range.label}`} pad>
            {series.length === 0 ? (
              <Notice tone={reason === undefined ? 'info' : 'warning'}>{reason ?? empty}</Notice>
            ) : (
              <LineChart label={`${spec.title}, last ${range.label}`} series={series} format={spec.format} {...(spec.min === undefined ? {} : { min: spec.min })} {...(span === undefined ? {} : { range: span })} />
            )}
          </SectionCard>
        );
      })}
    </Stack>
  );
}

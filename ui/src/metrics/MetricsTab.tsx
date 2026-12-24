import { LineChart, Notice, SectionCard, SegmentedControl, Stack, StatStrip } from '@omniviewdev/kit';
import { useMetricObservation } from '@omniviewdev/runtime/ui/v2';
import { useMemo, useState } from 'react';

import { PLUGIN_ID } from '../constants';
import type { Entry } from '../data/entries';

import { chartSeries, chartSpecs, currentValues, failureOf, metricIdsOf, metricTarget, RANGES, statItems, type RangeId } from './sections';

/** How often the current figures and the window of the history move forward. */
const REFRESH_MS = 60_000;

/**
 * The Metrics tab of a node, a virtual machine and a container: the current figures (read every minute) and the history over the last hour, day or week, from Proxmox's RRD. Both are the host's
 * observation of the backend's catalog; nothing is drawn for a metric the host did not answer.
 */
export function MetricsTab({ entry }: { readonly entry: Entry }) {
  const [rangeId, setRangeId] = useState<RangeId>('1h');
  const range = RANGES.find((candidate) => candidate.value === rangeId) ?? RANGES[0];
  const targets = useMemo(() => [metricTarget(entry)], [entry]);
  const metricIDs = metricIdsOf(entry.type);
  const base = { ownerPluginID: PLUGIN_ID, ownerConnectionID: entry.record.route.connection, resourceKey: entry.type, targets, metricIDs };
  const now = useMetricObservation({ ...base, shape: 'current', intervalMs: REFRESH_MS });
  const history = useMetricObservation({ ...base, shape: 'range', durationMs: range.durationMs, intervalMs: REFRESH_MS });
  const values = useMemo(() => currentValues(now.results), [now.results]);
  const specs = useMemo(() => chartSpecs(entry.type), [entry.type]);
  const failure = now.error?.message ?? history.error?.message ?? failureOf(now.results) ?? failureOf(history.results);
  const span = history.domain?.startMs != null && history.domain.endMs != null ? { startMs: history.domain.startMs, endMs: history.domain.endMs } : undefined;

  return (
    <Stack gap={12} pad={12}>
      {failure === undefined ? null : <Notice tone="warning" title="Some metrics could not be read">{failure}</Notice>}
      <StatStrip label="Current" items={statItems(entry.type, values)} />
      <SegmentedControl label="Time range" options={RANGES.map(({ value, label }) => ({ value, label }))} value={rangeId} onValueChange={setRangeId} />
      {specs.map((spec) => {
        const series = chartSeries(spec, history.results);
        return (
          <SectionCard key={spec.id} title={spec.title} meta={`last ${range.label}`}>
            {series.length === 0 ? (
              <Notice tone="info">{history.isLoading ? 'Reading the history…' : 'No history for this metric.'}</Notice>
            ) : (
              <LineChart label={`${spec.title}, last ${range.label}`} series={series} format={spec.format} {...(spec.min === undefined ? {} : { min: spec.min })} {...(span === undefined ? {} : { range: span })} />
            )}
          </SectionCard>
        );
      })}
    </Stack>
  );
}

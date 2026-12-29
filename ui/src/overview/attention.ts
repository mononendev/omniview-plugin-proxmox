import type { DetailListRow, DetailListSection } from '@omniviewdev/runtime/ui/pages/v1';
import type { ConnectionFindingsV1, ConnectionFindingV1 } from '@omniviewdev/runtime/ui/v2';

import { RESOURCE_KEYS } from '../constants';
import { objectRef } from '../kinds/sections';
import type { CephStatusSummary } from '../utils/cephStatus';

// What needs attention on a connection's overview: the findings of the plugin's checks (`checks/`), as the host's Problems list folds them, the Ceph health that Proxmox VE reports, and a refresh that failed. The checks are
// the one place that says what is wrong with a node, a storage or a guest: this page says what they found and never judges the objects itself. With no finding it says "nothing found" only where the checks judged everything.

/** The most finding rows the section shows; the rest are counted, and the Problems tool lists them. */
export const MAX_FINDING_ROWS = 10;

const ROLE: Readonly<Record<ConnectionFindingV1['severity'], 'error' | 'attention'>> = { fatal: 'error', error: 'error', warning: 'attention' };
const LABEL: Readonly<Record<ConnectionFindingV1['severity'], string>> = { fatal: 'Fatal', error: 'Error', warning: 'Warning' };

function findingRow(finding: ConnectionFindingV1): DetailListRow {
  const reference = finding.target?.reference;
  const name = finding.members > 1 ? `${finding.name} and ${String(finding.members - 1)} more` : finding.name;
  return {
    id: `finding:${finding.id}`,
    lead: { kind: 'status', label: LABEL[finding.severity], role: ROLE[finding.severity] },
    title: { kind: 'text', text: finding.title },
    meta: reference === undefined ? { kind: 'text', text: name } : objectRef(reference.address.id, reference.address.type, name),
    detail: finding.stale ? `${finding.sentence} (not confirmed since; it may be old)` : finding.sentence,
  };
}

/** The words of a type in "Not all checked": the type ids are the catalog's, not a person's. */
const TYPE_WORDS: Readonly<Record<string, string>> = {
  [RESOURCE_KEYS.node]: 'Nodes',
  [RESOURCE_KEYS.storage]: 'Storage',
  [RESOURCE_KEYS.virtualMachine]: 'Virtual machines',
  [RESOURCE_KEYS.container]: 'Containers',
  [RESOURCE_KEYS.task]: 'Tasks',
  [RESOURCE_KEYS.snapshot]: 'Snapshots',
};

/** Why the checks could not judge a type, in a person's words. */
const WHY_WORDS: Readonly<Record<string, string>> = {
  undecided: 'some checks cannot tell yet',
  unavailable: 'what the checks read is not available',
  denied: 'the token may not read what the checks need',
};

const gapWords = (type: string, why: string): string => `${TYPE_WORDS[type] ?? type}: ${WHY_WORDS[why] ?? why}`;

const note = (id: string, label: string, role: 'healthy' | 'attention' | 'error' | 'progress' | 'stopped', text: string, detail?: string): DetailListRow => ({
  id,
  lead: { kind: 'status', label, role },
  title: { kind: 'text', text },
  ...(detail === undefined ? {} : { detail }),
});

/** The section of what needs attention. */
export function attentionSection(found: ConnectionFindingsV1, ceph: CephStatusSummary | undefined, stale: boolean): DetailListSection {
  const rows: DetailListRow[] = [];
  if (stale) rows.push(note('stale', 'Warning', 'attention', 'The last refresh failed; figures may be stale'));
  for (const check of (ceph?.health.checks ?? []).filter((c) => !c.muted)) {
    rows.push(note(`ceph:${check.summary}`, check.severity === 'HEALTH_ERR' ? 'Error' : 'Warning', check.severity === 'HEALTH_ERR' ? 'error' : 'attention', `Ceph: ${check.summary}`));
  }
  const problems = rows.length;
  if (found.state === 'loading') {
    rows.push(note('checks', 'Reading', 'progress', 'Reading what the checks found'));
  } else if (found.state === 'unavailable') {
    rows.push(note('checks', 'Not known', 'stopped', 'What the checks found cannot be read here'));
  } else {
    const shown = found.findings.slice(0, MAX_FINDING_ROWS);
    rows.push(...shown.map(findingRow));
    const left = found.total - shown.reduce((sum, finding) => sum + finding.members, 0);
    if (left > 0) rows.push(note('more', 'More', 'attention', `${String(left)} more ${left === 1 ? 'finding' : 'findings'} in Problems`));
    if (found.muted > 0) rows.push(note('muted', 'Muted', 'stopped', `${String(found.muted)} ${found.muted === 1 ? 'finding is' : 'findings are'} snoozed or suppressed`));
    if (!found.checked) {
      rows.push(note('unchecked', 'Not all checked', 'attention', 'The checks could not judge everything', found.notChecked.length === 0 ? (found.why === undefined ? undefined : (WHY_WORDS[found.why] ?? found.why)) : found.notChecked.map((gap) => gapWords(gap.type, gap.why)).join('; ')));
    } else if (found.total === 0 && found.muted === 0 && problems === 0) {
      rows.push(note('well', 'Healthy', 'healthy', 'The checks found nothing wrong'));
    }
  }
  const counted = rows.filter((row) => row.id !== 'well' && row.id !== 'checks').length;
  return {
    kind: 'list',
    id: 'attention',
    title: counted === 0 ? 'Health' : 'Needs attention',
    ...(counted === 0 ? {} : { count: counted }),
    placement: 'main',
    rows,
  };
}

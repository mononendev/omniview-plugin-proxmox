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

/**
 * Ceph's health in one row: its status and how many errors and warnings it has, with a link to the Ceph status page that lists them. Each check of Ceph is said there, and in the Ceph plugin's findings where
 * that plugin is connected: one row for each would repeat a page beside the findings.
 */
function cephRow(ceph: CephStatusSummary): DetailListRow | undefined {
  const checks = ceph.health.checks.filter((check) => !check.muted);
  if (checks.length === 0) return undefined;
  const errors = checks.filter((check) => check.severity === 'HEALTH_ERR').length;
  const warnings = checks.length - errors;
  const counted = [errors === 0 ? '' : `${String(errors)} ${errors === 1 ? 'error' : 'errors'}`, warnings === 0 ? '' : `${String(warnings)} ${warnings === 1 ? 'warning' : 'warnings'}`].filter((part) => part !== '');
  return {
    id: 'ceph',
    lead: { kind: 'status', label: errors > 0 ? 'Error' : 'Warning', role: errors > 0 ? 'error' : 'attention' },
    title: { kind: 'text', text: `Ceph: ${ceph.health.status}, ${counted.join(' and ')}` },
    ...(ceph.fsid === '' ? {} : { meta: objectRef(ceph.fsid, RESOURCE_KEYS.cephCluster, 'Ceph status') }),
  };
}

const note = (id: string, label: string, role: 'healthy' | 'attention' | 'error' | 'progress' | 'stopped', text: string, detail?: string): DetailListRow => ({
  id,
  lead: { kind: 'status', label, role },
  title: { kind: 'text', text },
  ...(detail === undefined ? {} : { detail }),
});

/** The section of what needs attention; rightsMissing are the rights the token lacks for what Proxmox VE leaves out of its lists, said where the checks could not judge everything. */
export function attentionSection(found: ConnectionFindingsV1, ceph: CephStatusSummary | undefined, stale: boolean, rightsMissing: readonly string[] = []): DetailListSection {
  const rows: DetailListRow[] = [];
  if (stale) rows.push(note('stale', 'Warning', 'attention', 'The last refresh failed; figures may be stale'));
  const health = ceph === undefined ? undefined : cephRow(ceph);
  if (health !== undefined) rows.push(health);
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
      const why = found.notChecked.length === 0 ? (found.why === undefined ? undefined : (WHY_WORDS[found.why] ?? found.why)) : found.notChecked.map((gap) => gapWords(gap.type, gap.why)).join('; ');
      const rights = rightsMissing.length === 0 ? undefined : `The token lacks ${rightsMissing.length === 1 ? rightsMissing[0] : `${rightsMissing.slice(0, -1).join(', ')} and ${rightsMissing.at(-1)}`}.`;
      const detail = [why, rights].filter((part) => part !== undefined).join('. ');
      rows.push(note('unchecked', 'Not all checked', 'attention', 'The checks could not judge everything', detail === '' ? undefined : detail));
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

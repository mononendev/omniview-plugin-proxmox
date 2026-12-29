import { describe, expect, it } from 'vitest';

import { attentionSection } from './attention';

const finding = {
  id: 'f1', check: 'proxmox/storage.nearly-full', title: 'A storage is nearly full', severity: 'warning' as const, sentence: 'It is 93.4 percent full.', name: 'local', members: 1, stale: false,
  target: { connection: 'lab', reference: { address: { provider: 'proxmox', authority: 'a', type: 'proxmox::v1::Storage', scope: [], id: 'storage/pve1/local' } } },
};

describe('attentionSection', () => {
  it('says nothing is wrong only where the checks judged everything and found nothing', () => {
    const well = attentionSection({ state: 'ready', checked: true, total: 0, muted: 0, findings: [] }, undefined, false);
    expect(well.title).toBe('Health');
    expect(well.rows.map((row) => row.id)).toEqual(['well']);

    const unchecked = attentionSection({ state: 'ready', checked: false, why: 'denied', notChecked: [{ type: 'proxmox::v1::Node', why: 'denied' }], total: 0, muted: 0, findings: [] }, undefined, false);
    expect(unchecked.rows.map((row) => row.id)).toEqual(['unchecked']);
    expect(unchecked.title).toBe('Needs attention');
    expect(unchecked.rows[0]?.detail).toBe('Nodes: the token may not read what the checks need');
    const mixed = attentionSection({ state: 'ready', checked: false, why: 'undecided', notChecked: [{ type: 'proxmox::v1::Container', why: 'undecided' }, { type: 'proxmox::v1::Storage', why: 'unavailable' }], total: 0, muted: 0, findings: [] }, undefined, false);
    expect(mixed.rows[0]?.detail).toBe('Containers: some checks cannot tell yet; Storage: what the checks read is not available');
    expect(mixed.rows[0]?.detail).not.toContain('proxmox::');

    const unknown = attentionSection({ state: 'unavailable' }, undefined, false);
    expect(unknown.rows.map((row) => row.id)).toEqual(['checks']);
    expect(unknown.rows.some((row) => row.id === 'well')).toBe(false);
  });

  it('lists what the checks found, with a link to the object, and counts what it leaves out', () => {
    const found = attentionSection({ state: 'ready', checked: true, total: 13, muted: 1, findings: Array.from({ length: 12 }, (_, i) => ({ ...finding, id: `f${String(i)}` })) }, undefined, true);
    expect(found.rows[0]?.id).toBe('stale');
    expect(found.rows.filter((row) => row.id.startsWith('finding:'))).toHaveLength(10);
    expect(found.rows[1]).toMatchObject({ title: { kind: 'text', text: 'A storage is nearly full' }, detail: 'It is 93.4 percent full.', meta: { kind: 'ref', text: 'local' } });
    expect(found.rows.map((row) => row.id).slice(-2)).toEqual(['more', 'muted']);
    expect(found.rows.find((row) => row.id === 'more')?.title).toEqual({ kind: 'text', text: '3 more findings in Problems' });
  });

  it('says the health of Ceph in one row with a link to its status, not each of its checks', () => {
    const check = (code: string, severity: string, muted = false) => ({ code, severity, summary: code, details: [], muted });
    const ceph = { fsid: 'c4edd188', health: { status: 'HEALTH_ERR', checks: [check('OSD_DOWN', 'HEALTH_WARN'), check('OSD_HOST_DOWN', 'HEALTH_WARN'), check('PG_AVAILABILITY', 'HEALTH_ERR'), check('MON_DISK_LOW', 'HEALTH_WARN', true)] }, services: [], progress: [] };
    const section = attentionSection({ state: 'ready', checked: true, total: 0, muted: 0, findings: [] }, ceph, false);
    expect(section.rows.map((row) => row.id)).toEqual(['ceph']);
    expect(section.rows[0]).toMatchObject({ lead: { role: 'error' }, title: { kind: 'text', text: 'Ceph: HEALTH_ERR, 1 error and 2 warnings' }, meta: { kind: 'ref', text: 'Ceph status', to: { params: { id: 'c4edd188' } } } });
    expect(section.count).toBe(1);
  });
});

describe('the figures and the checks of a token that may not read everything', () => {
  it('shows a missing figure as a dash, never as zero, and names the rights it lacks', async () => {
    const { analyzeCluster } = await import('../utils/clusterOverview');
    const { capacityStats, overviewSections } = await import('./sections');
    const node = { id: 'node/pve-sandbox', type: 'node', status: 'online', node: 'pve-sandbox' };
    const vm = { id: 'qemu/291', type: 'qemu', status: 'running', node: 'pve-sandbox', maxcpu: 1, cpu: 0.5, maxmem: 64 * 2 ** 20, mem: 2 ** 20, name: 'b', vmid: 291 };
    const overview = analyzeCluster([node], [], [vm], []);
    const notes = capacityStats(overview, undefined).map((item) => `${String(item.value)} | ${String(item.note)}`);
    expect(notes).toEqual(['null | — of — cores busy · 1 vCPUs on running guests', 'null | — of — · 64.0 MiB assigned to running guests', 'null | — of — · — available storages, shared ones counted once']);
    expect(notes.join(' ')).not.toMatch(/\b0 B|0\.0 of|<1m/);
    const sections = overviewSections(overview, undefined, false, { state: 'ready', checked: false, why: 'undecided', notChecked: [{ type: 'proxmox::v1::Node', why: 'undecided' }], total: 0, muted: 0, findings: [] });
    const attention = sections[0] as { rows: { id: string; detail?: string }[] };
    expect(attention.rows[0]?.detail).toBe('Nodes: some checks cannot tell yet. The token lacks Sys.Audit on /nodes/pve-sandbox and Datastore.Audit on /storage.');
    const nodes = sections.find((section) => section.id === 'nodes') as { columns: { id: string; cell: (row: unknown) => unknown }[]; rows: unknown[] };
    expect(nodes.columns.find((column) => column.id === 'uptime')?.cell(nodes.rows[0])).toEqual({ kind: 'none' });
  });
});

import { isIconName } from '@omniviewdev/kit';
import type { PageV1, SidebarNodeV1 } from '@omniviewdev/runtime/ui/pages/v1';
import { typeVisualKey } from '@omniviewdev/runtime/ui/v2';
import { admit } from '@omniviewdev/runtime/ui/testing';
import { describe, expect, it } from 'vitest';

import { PROVIDER } from './constants';
import * as entry from './entry';
import { contributionV1 } from './entry';
import { KINDS } from './kinds';
import { resourceNodes } from './sidebar';

// The contribution as the host reads it: the bundle's one export, a page for every entry of the sidebar, a list and a page of one object for every type, and glyphs the kit draws.

function leavesOf(nodes: readonly SidebarNodeV1[]): readonly SidebarNodeV1[] {
  return nodes.flatMap((node) => (node.children === undefined ? [node] : leavesOf(node.children)));
}

const iconsOf = (nodes: readonly SidebarNodeV1[]): readonly string[] => nodes.flatMap((node) => [node.icon, ...iconsOf(node.children ?? [])]);

describe('the contribution', () => {
  it('is the bundle’s only export, and the host admits it', () => {
    expect(Object.keys(entry)).toEqual(['contributionV1']);
    expect(admit({ contributionV1 }, 'proxmox')).toMatchObject({ ok: true });
  });

  it('opens a page for every leaf of the sidebar, and its home', () => {
    const { pages, sidebar, home } = contributionV1;
    for (const nodes of [sidebar.nodes, resourceNodes(false)]) {
      for (const leaf of leavesOf(nodes)) expect(Object.hasOwn(pages, leaf.page ?? leaf.id), leaf.id).toBe(true);
    }
    expect(contributionV1.pages[home]).toMatchObject({ kind: 'overview' });
  });

  it('leads back to the clusters from a page of a connection, and does not stop there when the plugin is opened', () => {
    for (const nodes of [contributionV1.sidebar.nodes, resourceNodes(false)]) expect(nodes[0]).toMatchObject({ id: 'clusters', label: 'Clusters' });
    expect(contributionV1.pages.clusters).toMatchObject({ kind: 'custom', scope: 'plugin' });
    // A `landing` is what the window opens also when there is one cluster and nothing to choose.
    expect(contributionV1).not.toHaveProperty('landing');
  });

  it('gives every type a list and a page of one object, of its own type', () => {
    const pages: Readonly<Record<string, PageV1>> = contributionV1.pages;
    for (const kind of KINDS) {
      const key = typeVisualKey(PROVIDER, kind.type);
      expect(pages[kind.page], kind.page).toMatchObject({ kind: 'list', resourceType: key });
      expect(pages[kind.detailPage], kind.detailPage).toMatchObject({ kind: 'detail', resourceType: key });
    }
  });

  it('leaves Ceph out of the sidebar of a connection that has none, and keeps the rest', () => {
    const withCeph = leavesOf(resourceNodes(true)).map((leaf) => leaf.id);
    const without = leavesOf(resourceNodes(false)).map((leaf) => leaf.id);
    expect(withCeph).toEqual(expect.arrayContaining(['ceph-cluster', 'ceph-osds', 'virtual-machines', 'tasks']));
    expect(without.filter((id) => id.startsWith('ceph-'))).toEqual([]);
    expect(without).toEqual(expect.arrayContaining(['overview', 'topology', 'nodes', 'storage', 'virtual-machines', 'containers', 'tasks', 'snapshots']));
  });

  it('draws only glyphs the kit has', () => {
    const icons = [
      contributionV1.rail.icon,
      ...iconsOf(contributionV1.sidebar.nodes),
      ...Object.values(contributionV1.pages).flatMap((page) => ('icon' in page && typeof page.icon === 'string' ? [page.icon] : [])),
      ...KINDS.map((kind) => kind.tile.icon),
    ];
    expect(icons.filter((icon) => !isIconName(icon))).toEqual([]);
  });

  it('opens a search result at the page of its object, and no other provider’s', () => {
    const { resourceTarget } = contributionV1.palette;
    const address = { provider: PROVIDER, type: 'proxmox::v1::VirtualMachine', id: 'qemu/100', scope: [] };
    expect(resourceTarget(address)).toEqual({ page: 'virtual-machine', params: { id: 'qemu/100' } });
    expect(resourceTarget({ ...address, provider: 'kubernetes' })).toBeUndefined();
    expect(resourceTarget({ ...address, type: 'proxmox::v1::Nothing' })).toBeUndefined();
  });
});

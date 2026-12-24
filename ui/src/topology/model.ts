import type { CanvasEdge, CanvasNode, GraphGroup, GraphKind } from '@omniviewdev/kit';
import type { GraphNeighbourhood } from '@omniviewdev/runtime/ui/v2';

import { RESOURCE_KEYS } from '../constants';
import type { Entry } from '../data/entries';
import { kindOf } from '../kinds';
import { formatBytes, nameOfGuest, statusRole } from '../utils/format';
import { parseStorageId } from '../utils/refs';

// The topology of a cluster as the graph canvas draws it: every node of the cluster as a group, the guests running on it and its storage inside the group, and a line from each guest to the storage that
// holds its disks. The lines are the host's relationship graph, read around each node (the neighbourhood two steps `up` from a node reaches the guests and storage that run on it and the storage those guests
// use); the groups are where guests and storage run.

export const GRAPH_KINDS: Readonly<Record<string, GraphKind>> = {
  [RESOURCE_KEYS.virtualMachine]: { label: 'Virtual machine', hue: 'purple', glyph: 'layers' },
  [RESOURCE_KEYS.container]: { label: 'Container', hue: 'cyan', glyph: 'box' },
  [RESOURCE_KEYS.storage]: { label: 'Storage', hue: 'blue', glyph: 'hard-drive' },
};

/** The types the canvas draws as nodes. */
const DRAWN: ReadonlySet<string> = new Set([RESOURCE_KEYS.virtualMachine, RESOURCE_KEYS.container, RESOURCE_KEYS.storage]);

const naturally = (a: string, b: string): number => a.localeCompare(b, undefined, { numeric: true });

function kicker(entry: Entry): string {
  const { data } = entry;
  if (entry.type === RESOURCE_KEYS.storage) {
    const parts = [data.plugintype, data.shared === 1 ? 'shared' : undefined].filter(Boolean).map(String);
    if (typeof data.disk === 'number' && typeof data.maxdisk === 'number' && data.maxdisk > 0) parts.push(`${formatBytes(data.disk)} / ${formatBytes(data.maxdisk)}`);
    return parts.join(' · ');
  }
  const vmid = data.vmid ?? entry.id.split('/')[1];
  return `${entry.type === RESOURCE_KEYS.container ? 'CT' : 'VM'} ${String(vmid)}`;
}

function nameOf(entry: Entry): string {
  if (entry.type === RESOURCE_KEYS.storage) return parseStorageId(entry.id).storage;
  return typeof entry.data.name === 'string' && entry.data.name !== '' ? entry.data.name : nameOfGuest(entry.data, entry.id);
}

export type Topology = {
  readonly nodes: readonly CanvasNode[];
  readonly edges: readonly CanvasEdge[];
  readonly groups: readonly GraphGroup[];
};

/**
 * The canvas of a cluster: `objects` are what the lists hold (names, status), `graphs` what the host's graph said around each node. A storage entry of a shared storage is on every node, so it is in the group of
 * the node its own entry says. An edge is drawn only between two nodes that are drawn.
 */
export function topologyOf(objects: ReadonlyMap<string, Entry>, graphs: readonly GraphNeighbourhood[]): Topology {
  const entries = [...objects.values()];
  const groups: GraphGroup[] = entries
    .filter((entry) => entry.type === RESOURCE_KEYS.node)
    .sort((a, b) => naturally(String(a.data.node ?? a.id), String(b.data.node ?? b.id)))
    .map((entry) => ({ id: entry.id, label: String(entry.data.node ?? entry.id), kind: 'placement' as const, hue: 'gray' as const }));
  const known = new Set(groups.map((group) => group.id));
  const nodes: CanvasNode[] = entries
    .filter((entry) => DRAWN.has(entry.type))
    .sort((a, b) => naturally(a.id, b.id))
    .map((entry) => {
      const group = `node/${String(entry.data.node ?? '')}`;
      const status = typeof entry.data.status === 'string' ? { role: statusRole(entry.data.status), label: entry.data.status } : undefined;
      return {
        id: entry.id,
        kind: entry.type,
        label: nameOf(entry),
        sublabel: kicker(entry),
        step: 0,
        state: 'present' as const,
        ...(status === undefined ? {} : { status }),
        ...(known.has(group) ? { groupId: group } : {}),
      };
    });
  const drawn = new Set(nodes.map((node) => node.id));
  const edges = new Map<string, CanvasEdge>();
  for (const graph of graphs) {
    for (const edge of graph.edges) {
      if (edge.type !== 'uses') continue;
      const from = graph.nodes[edge.source]?.resource.reference.address.id;
      const to = graph.nodes[edge.target]?.resource.reference.address.id;
      if (from === undefined || to === undefined || !drawn.has(from) || !drawn.has(to)) continue;
      const id = `${from}>${to}`;
      edges.set(id, { id, from, to, label: 'stores disks on', role: 'reference', state: 'present', directed: true });
    }
  }
  return { nodes, edges: [...edges.values()], groups };
}

/** What a node of the canvas opens: its object, by the page of its type. */
export function pageOf(type: string): string | undefined {
  return kindOf(type)?.detailPage;
}

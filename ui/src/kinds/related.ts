import type { DetailListRow, DetailSection } from '@omniviewdev/runtime/ui/pages/v1';
import type { GraphNeighbourhood } from '@omniviewdev/runtime/ui/v2';

import { objectRef } from './sections';
import { kindOf } from './index';

// The Related tab: the resources one relationship away from an object in the host's graph, as the backend declares them (guest runs on node, guest uses storage, storage runs on node, task runs on node,
// snapshot is a member of its guest). `up` follows a relationship from the resource it reads to, `down` from the one it reads from: a guest's node and storage are its `down`, a node's guests and storage its `up`.

/** What the object does to the others (outgoing) and what the others do to it (incoming), by relationship. */
const OUTGOING: Readonly<Record<string, string>> = { runs_on: 'Runs on', uses: 'Uses', member_of: 'Member of' };
const INCOMING: Readonly<Record<string, string>> = { runs_on: 'Running here', uses: 'Used by', member_of: 'Members' };

/** The sections of the Related tab: one list for each relationship and direction, each row a link to the related object's page. */
export function relatedSections(graph: GraphNeighbourhood): readonly DetailSection[] {
  const root = 0;
  const rows = new Map<string, DetailListRow[]>();
  const order: string[] = [];
  for (const edge of graph.edges) {
    const outgoing = edge.source === root;
    const incoming = edge.target === root;
    if (outgoing === incoming) continue;
    const otherIndex = outgoing ? edge.target : edge.source;
    const other = graph.nodes[otherIndex];
    if (other === undefined || other.stub !== undefined) continue;
    const { type, id } = other.resource.reference.address;
    const title = (outgoing ? OUTGOING : INCOMING)[edge.type] ?? (outgoing ? `${edge.type} →` : `← ${edge.type}`);
    const kind = kindOf(type);
    let list = rows.get(title);
    if (list === undefined) {
      list = [];
      rows.set(title, list);
      order.push(title);
    }
    list.push({ id: `${title}/${id}`, title: objectRef(id, type, id), ...(kind === undefined ? {} : { detail: kind.kind }), ...(other.unresolved ? { tip: 'Not listed yet' } : {}) });
  }
  return order.map((title) => {
    const list = rows.get(title) ?? [];
    return { kind: 'list', id: title, title, count: list.length, placement: 'main', rows: list.sort((a, b) => a.id.localeCompare(b.id, undefined, { numeric: true })) } as const;
  });
}

import type { Cell } from '@omniviewdev/kit';

import type { Entry } from '../data/entries';
import { RESOURCE_KEYS } from '../constants';
import { numberOf } from '../utils/format';
import { guestOfSnapshot, resourceKeyOf } from '../utils/refs';

import { boolCell, textCell, timeCell } from './cells';
import type { KindDefinition } from './definition';

/** Where a guest's page is: the guest a snapshot belongs to, as a link. */
function guestCell(entry: Entry): Cell {
  const guest = guestOfSnapshot(entry.id);
  const type = guest === undefined ? undefined : resourceKeyOf(guest);
  if (guest === undefined || type === undefined) return { kind: 'none' };
  const page = type === RESOURCE_KEYS.container ? 'container' : 'virtual-machine';
  return { kind: 'ref', text: guest, to: { page, params: { id: guest } } };
}

export const snapshotKind: KindDefinition = {
  type: RESOURCE_KEYS.snapshot,
  page: 'snapshots',
  detailPage: 'snapshot',
  kind: 'Snapshot',
  nouns: { one: 'Snapshot', other: 'Snapshots' },
  category: 'Activity',
  tile: { icon: 'camera', tone: 'neutral' },
  name: (entry) => String(entry.data.name ?? entry.id),
  defaultSort: { column: 'snaptime', direction: 'descending' },
  columns: [
    { id: 'name', header: 'Name', fit: 'id', cell: (entry) => textCell(entry.data, 'name'), sort: 'text', sortValue: (entry) => String(entry.data.name ?? entry.id) },
    { id: 'guest', header: 'Guest', fit: 'fixed', width: 140, cell: guestCell, sort: 'text', sortValue: (entry) => guestOfSnapshot(entry.id) },
    { id: 'description', header: 'Description', fit: 'flex', cell: (entry) => textCell(entry.data, 'description') },
    { id: 'snaptime', header: 'Taken', fit: 'fixed', width: 160, cell: (entry) => timeCell(entry.data, 'snaptime'), sort: 'number', sortValue: (entry) => numberOf(entry.data.snaptime) },
    { id: 'vmstate', header: 'RAM saved', fit: 'fixed', width: 100, cell: (entry) => boolCell(entry.data, 'vmstate'), sort: 'number', sortValue: (entry) => (entry.data.vmstate === 1 || entry.data.vmstate === true ? 1 : 0) },
  ],
};

import { RESOURCE_KEYS } from '../constants';
import { numberOf } from '../utils/format';

import { bytesCell, countCell, RATIO_COLUMN_WIDTH, stateOfField, statusCell, textCell, usageCell } from './cells';
import type { KindDefinition } from './definition';

export const nodeKind: KindDefinition = {
  type: RESOURCE_KEYS.node,
  page: 'nodes',
  detailPage: 'node',
  kind: 'Node',
  nouns: { one: 'Node', other: 'Nodes' },
  category: 'Cluster',
  tile: { icon: 'server', tone: 'orange' },
  name: (entry) => String(entry.data.node ?? entry.id),
  state: stateOfField('status'),
  defaultSort: { column: 'node', direction: 'ascending' },
  columns: [
    { id: 'node', header: 'Node', fit: 'id', cell: (entry) => textCell(entry.data, 'node'), sort: 'text', sortValue: (entry) => String(entry.data.node ?? entry.id) },
    { id: 'status', header: 'Status', fit: 'fixed', width: 120, cell: (entry) => statusCell(entry.data, 'status'), sort: 'text', sortValue: (entry) => String(entry.data.status ?? '') },
    { id: 'maxcpu', header: 'CPUs', fit: 'fixed', width: 72, align: 'end', cell: (entry) => countCell(entry.data, 'maxcpu'), sort: 'number', sortValue: (entry) => numberOf(entry.data.maxcpu) },
    { id: 'cpu', header: 'CPU', fit: 'fixed', width: RATIO_COLUMN_WIDTH, cell: (entry) => usageCell(entry.data, 'cpu', 'CPU'), sort: 'number', sortValue: (entry) => numberOf(entry.data.cpu) },
    { id: 'mem', header: 'Memory', fit: 'fixed', width: 100, align: 'end', cell: (entry) => bytesCell(entry.data, 'mem'), sort: 'number', sortValue: (entry) => numberOf(entry.data.mem) },
    { id: 'maxmem', header: 'Max memory', fit: 'fixed', width: 110, align: 'end', cell: (entry) => bytesCell(entry.data, 'maxmem'), sort: 'number', sortValue: (entry) => numberOf(entry.data.maxmem) },
    { id: 'maxdisk', header: 'Root disk', fit: 'fixed', width: 100, align: 'end', cell: (entry) => bytesCell(entry.data, 'maxdisk'), sort: 'number', sortValue: (entry) => numberOf(entry.data.maxdisk) },
  ],
};

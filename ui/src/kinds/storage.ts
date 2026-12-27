import { RESOURCE_KEYS } from '../constants';
import { numberOf, present, stringify } from '../utils/format';

import { bytesCell, RATIO_COLUMN_WIDTH, ratioCell, stateOfField, statusCell, textCell, USAGE_THRESHOLDS } from './cells';
import type { KindDefinition } from './definition';

export const storageKind: KindDefinition = {
  type: RESOURCE_KEYS.storage,
  page: 'storage',
  detailPage: 'storage-entry',
  kind: 'Storage',
  nouns: { one: 'Storage', other: 'Storage' },
  category: 'Cluster',
  tile: { icon: 'hard-drive', tone: 'blue' },
  name: ({ data, id }) => {
    const { storage, node } = data;
    if (present(storage)) return present(node) ? `${stringify(storage)} on ${stringify(node)}` : stringify(storage);
    return id;
  },
  state: stateOfField('status'),
  defaultSort: { column: 'storage', direction: 'ascending' },
  columns: [
    { id: 'storage', header: 'Storage', fit: 'id', cell: (entry) => textCell(entry.data, 'storage'), sort: 'text', sortValue: (entry) => String(entry.data.storage ?? entry.id) },
    { id: 'node', header: 'Node', fit: 'flex', cell: (entry) => textCell(entry.data, 'node'), sort: 'text', sortValue: (entry) => String(entry.data.node ?? '') },
    { id: 'status', header: 'Status', fit: 'fixed', width: 120, cell: (entry) => statusCell(entry.data, 'status'), sort: 'text', sortValue: (entry) => String(entry.data.status ?? '') },
    { id: 'plugintype', header: 'Type', fit: 'fixed', width: 100, cell: (entry) => textCell(entry.data, 'plugintype'), sort: 'text', sortValue: (entry) => String(entry.data.plugintype ?? '') },
    { id: 'content', header: 'Content', fit: 'flex', cell: (entry) => textCell(entry.data, 'content') },
    { id: 'disk', header: 'Used', fit: 'fixed', width: 100, align: 'end', cell: (entry) => bytesCell(entry.data, 'disk'), sort: 'number', sortValue: (entry) => numberOf(entry.data.disk) },
    { id: 'maxdisk', header: 'Size', fit: 'fixed', width: 100, align: 'end', cell: (entry) => bytesCell(entry.data, 'maxdisk'), sort: 'number', sortValue: (entry) => numberOf(entry.data.maxdisk) },
    {
      id: 'usage',
      header: 'Usage',
      fit: 'fixed',
      width: RATIO_COLUMN_WIDTH,
      cell: ({ data }) => {
        const used = numberOf(data.disk);
        const size = numberOf(data.maxdisk);
        return ratioCell(used === undefined || !size ? undefined : used / size, 'Storage used', USAGE_THRESHOLDS);
      },
      sort: 'number',
      sortValue: ({ data }) => {
        const used = numberOf(data.disk);
        const size = numberOf(data.maxdisk);
        return used === undefined || !size ? undefined : used / size;
      },
    },
  ],
};

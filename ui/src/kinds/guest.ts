import type { Cell } from '@omniviewdev/kit';

import type { Entry } from '../data/entries';
import { nameOfGuest, numberOf } from '../utils/format';
import { parseStorageId, refsOf } from '../utils/refs';

import { bytesCell, countCell, none, RATIO_COLUMN_WIDTH, statusCell, tagsCell, textCell, usageCell } from './cells';
import type { KindColumn } from './definition';

/** Storage a guest uses, by name; storage on another node than the guest's is shown with that node. */
export function guestStorage(entry: Entry): string[] | undefined {
  return refsOf(entry.data).storage?.map((id) => {
    const { node, storage } = parseStorageId(id);
    return node === entry.data.node ? storage : `${storage} (${node})`;
  });
}

function storageCell(entry: Entry): Cell {
  const names = guestStorage(entry);
  return names === undefined || names.length === 0 ? none() : { kind: 'tags', items: names.map((text) => ({ text, icon: 'hard-drive' })) };
}

/** A guest is a template when Proxmox says so; a template cannot run. */
export const isTemplateEntry = (entry: Entry): boolean => entry.data.template === 1 || entry.data.template === true;

/** The name of a guest: `name (vmid)`. */
export const guestName = (entry: Entry): string => nameOfGuest(entry.data, entry.id);

/** The columns of a VM's and a container's table. */
export const GUEST_COLUMNS: readonly KindColumn[] = [
  { id: 'name', header: 'Name', fit: 'id', cell: (entry) => textCell(entry.data, 'name'), sort: 'text', sortValue: (entry) => String(entry.data.name ?? entry.id) },
  { id: 'vmid', header: 'VMID', fit: 'fixed', width: 80, cell: (entry) => textCell(entry.data, 'vmid', true), sort: 'number', sortValue: (entry) => numberOf(entry.data.vmid) },
  { id: 'node', header: 'Node', fit: 'flex', cell: (entry) => textCell(entry.data, 'node'), sort: 'text', sortValue: (entry) => String(entry.data.node ?? '') },
  { id: 'status', header: 'Status', fit: 'fixed', width: 120, cell: (entry) => (isTemplateEntry(entry) ? { kind: 'status', label: 'template', role: 'info' } : statusCell(entry.data, 'status')), sort: 'text', sortValue: (entry) => String(entry.data.status ?? '') },
  { id: 'maxcpu', header: 'vCPUs', fit: 'fixed', width: 72, align: 'end', cell: (entry) => countCell(entry.data, 'maxcpu'), sort: 'number', sortValue: (entry) => numberOf(entry.data.maxcpu) },
  { id: 'cpu', header: 'CPU', fit: 'fixed', width: RATIO_COLUMN_WIDTH, cell: (entry) => usageCell(entry.data, 'cpu', 'CPU'), sort: 'number', sortValue: (entry) => numberOf(entry.data.cpu) },
  { id: 'mem', header: 'Memory', fit: 'fixed', width: 100, align: 'end', cell: (entry) => bytesCell(entry.data, 'mem'), sort: 'number', sortValue: (entry) => numberOf(entry.data.mem) },
  { id: 'maxmem', header: 'Max memory', fit: 'fixed', width: 110, align: 'end', cell: (entry) => bytesCell(entry.data, 'maxmem'), sort: 'number', sortValue: (entry) => numberOf(entry.data.maxmem) },
  { id: 'maxdisk', header: 'Disk', fit: 'fixed', width: 100, align: 'end', cell: (entry) => bytesCell(entry.data, 'maxdisk'), sort: 'number', sortValue: (entry) => numberOf(entry.data.maxdisk) },
  { id: 'storage', header: 'Storage', fit: 'flex', cell: storageCell },
  { id: 'tags', header: 'Tags', fit: 'flex', cell: (entry) => tagsCell(entry.data, 'tags') },
];


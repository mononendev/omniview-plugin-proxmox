import type { HostRecord } from '@omniviewdev/runtime/ui/v2';

import type { Entry } from '../data/entries';
import type { ProxmoxObject } from '../utils/format';

// Fixtures for the tests: an entry as the data layer makes it from a host record, for a type and a Proxmox object, without a host.

/** The host record of an object of the connection `east`. */
export function hostRecord(type: string, id: string, body: Record<string, unknown>): HostRecord {
  return {
    key: `${type}/${id}`,
    addressKey: `proxmox/${type}/${id}`,
    targetId: 'target',
    route: { connection: 'east' },
    record: { reference: { address: { provider: 'proxmox', authority: 'east', type, scope: [], id } }, representation: { id: 'native', revision: '1' }, body },
  } as unknown as HostRecord;
}

/** An entry of the type, the way the lists and the pages of one object see it. */
export function entryOf(type: string, id: string, data: Record<string, unknown>): Entry {
  const record = hostRecord(type, id, data);
  return { key: record.key, id, type, data: { id, ...data } as ProxmoxObject, record };
}

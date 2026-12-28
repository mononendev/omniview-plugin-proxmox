import type { HostRecord } from '@omniviewdev/runtime/ui/v2';

import type { ProxmoxObject } from '../utils/format';

/** One listed object: its decoded body, the host's record of it, and its type. */
export type Entry = {
  /** The record's key in its view. */
  readonly key: string;
  /** The backend ID: `qemu/100`, `node/apollo`, `osd.19`. */
  readonly id: string;
  /** The resource type: `proxmox::v1::VirtualMachine`. */
  readonly type: string;
  readonly data: ProxmoxObject;
  readonly record: HostRecord;
};

// A record that did not change is the same object in the next delivery, so its entry is too: a list sees an unchanged row as unchanged.
const entries = new WeakMap<HostRecord, Entry>();

/** The entry of a host record. */
export function entryOf(record: HostRecord): Entry {
  const known = entries.get(record);
  if (known !== undefined) return known;
  const { type, id } = record.record.reference.address;
  const entry: Entry = { key: record.key, id, type, data: record.record.body as unknown as ProxmoxObject, record };
  entries.set(record, entry);
  return entry;
}

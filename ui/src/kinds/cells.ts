import type { Cell, StatusRole } from '@omniviewdev/kit';

import { fieldValue, numberOf, present, statusRole, stringify, type NativeObject } from '../utils/format';

/** The cell of a missing value: the kit draws the dash, with the reason as its tip. */
export const none = (reason?: string): Cell => (reason === undefined ? { kind: 'none' } : { kind: 'none', reason });

/** A field as plain text. */
export function textCell(data: NativeObject, field: string, mono = false): Cell {
  const value = stringify(fieldValue(data, field));
  return value === '' ? none() : mono ? { kind: 'text', text: value, mono } : { kind: 'text', text: value };
}

/** A whole count: vCPUs, OSD count, PG count. */
export function countCell(data: NativeObject, field: string): Cell {
  const value = numberOf(fieldValue(data, field));
  return value === undefined ? none() : { kind: 'number', value };
}

/** A byte count, drawn as KiB/MiB/… and right-aligned by the table. */
export function bytesCell(data: NativeObject, field: string): Cell {
  const value = numberOf(fieldValue(data, field));
  return value === undefined ? none() : { kind: 'quantity', value, unit: 'bytes' };
}

/** The width of a table column of ratio cells: the bar at its least width, the percentage beside it and the cell's padding. A fixed column does not clip, so a narrower one draws over the next. */
export const RATIO_COLUMN_WIDTH = 128;

/**
 * A fraction 0–1, drawn as a ratio bar and a percentage; zones colour it (`thresholds`). The kit writes the percentage: a `text` of ours would reserve 18 characters beside the bar. A usage below zero
 * is no value: Proxmox VE answers a negative CPU for the first sample after a container starts again.
 */
export function ratioCell(value: number | undefined, label: string, thresholds?: readonly { readonly at: number; readonly tone: 'success' | 'warning' | 'error' }[]): Cell {
  if (value === undefined || value < 0) return none();
  return { kind: 'ratio', value, label, ...(thresholds === undefined ? {} : { thresholds }) };
}

/** Usage zones: green to 60 %, amber to 85 %, red above. */
export const USAGE_THRESHOLDS = [
  { at: 0.6, tone: 'warning' },
  { at: 0.85, tone: 'error' },
] as const;

/** A fraction of a field, as a usage ratio. */
export function usageCell(data: NativeObject, field: string, label: string): Cell {
  return ratioCell(numberOf(fieldValue(data, field)), label, USAGE_THRESHOLDS);
}

/** A status value as the kit's status: its word and role. */
export function statusCell(data: NativeObject, field: string): Cell {
  const raw = fieldValue(data, field);
  const label = stringify(raw);
  return label === '' ? none() : { kind: 'status', label, role: statusRole(raw) };
}

/** A boolean-like field: Proxmox sends 1/0, Ceph true/false. */
export function boolCell(data: NativeObject, field: string): Cell {
  const raw = fieldValue(data, field);
  if (!present(raw)) return none();
  return { kind: 'bool', value: raw === true || raw === 1 || raw === '1' || raw === 'true', trueLabel: 'Yes', falseLabel: 'No' };
}

/** An instant given in epoch seconds. */
export function timeCell(data: NativeObject, field: string): Cell {
  const seconds = numberOf(fieldValue(data, field));
  return seconds === undefined ? none() : { kind: 'time', at: seconds * 1000, show: 'datetime' };
}

/** Proxmox tags are `a;b c`: one chip each. */
export function tagsCell(data: NativeObject, field: string): Cell {
  const items = stringify(fieldValue(data, field))
    .split(/[;, ]+/)
    .filter((tag) => tag !== '')
    .map((text) => ({ text }));
  return items.length === 0 ? none() : { kind: 'tags', items };
}

/** The state of an object as its header says it: the word of a status field and its role. */
export function stateOfField(field: string): (entry: { readonly data: NativeObject }) => { readonly label: string; readonly role: StatusRole } | undefined {
  return ({ data }) => {
    const raw = fieldValue(data, field);
    const label = stringify(raw);
    return label === '' ? undefined : { label, role: statusRole(raw) };
  };
}

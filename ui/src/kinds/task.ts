import type { Cell, StatusRole } from '@omniviewdev/kit';

import { RESOURCE_KEYS } from '../constants';
import { numberOf, stringify } from '../utils/format';

import { none, textCell, timeCell } from './cells';
import type { KindDefinition } from './definition';

/** The state of a task in words: Proxmox lists `OK`, `WARNINGS: n` or the error text for a finished task, and nothing for one still running; a read of one task says `running` or `stopped` with the result in `exitstatus`. */
export function taskResult(data: Record<string, unknown>): string {
  const exit = stringify(data.exitstatus);
  const status = stringify(data.status);
  if (exit !== '') return exit;
  if (status === 'running') return 'running';
  if (status === 'stopped') return 'stopped';
  if (status !== '') return status;
  return numberOf(data.endtime) === undefined ? 'running' : 'OK';
}

/** The word and role of a task's result. */
export function taskStatus(data: Record<string, unknown>): { readonly label: string; readonly role: StatusRole; readonly tip?: string } {
  const result = taskResult(data);
  if (result === 'running') return { label: 'Running', role: 'running' };
  if (result === 'OK') return { label: 'OK', role: 'healthy' };
  if (result === 'stopped') return { label: 'Stopped', role: 'stopped' };
  if (result.startsWith('WARNINGS')) return { label: result, role: 'attention' };
  return { label: 'Failed', role: 'error', tip: result };
}

export function taskStatusCell(data: Record<string, unknown>): Cell {
  const { label, role, tip } = taskStatus(data);
  return tip === undefined ? { kind: 'status', label, role } : { kind: 'status', label, role, tip };
}

const TASK_TEXT = (entry: { readonly data: Record<string, unknown>; readonly id: string }): string => String(entry.data.upid ?? entry.id);

export const taskKind: KindDefinition = {
  type: RESOURCE_KEYS.task,
  page: 'tasks',
  detailPage: 'task',
  kind: 'Task',
  nouns: { one: 'Task', other: 'Tasks' },
  category: 'Activity',
  tile: { icon: 'list-checks', tone: 'neutral' },
  name: TASK_TEXT,
  state: (entry) => {
    const { label, role } = taskStatus(entry.data);
    return { label, role };
  },
  // The table's Status says Failed, with the error in its tip; the page says the error itself.
  summaryRows: (entry) => {
    const { tip } = taskStatus(entry.data);
    return tip === undefined ? [] : [{ id: 'error', label: 'Error', cell: { kind: 'text', text: tip } }];
  },
  defaultSort: { column: 'starttime', direction: 'descending' },
  columns: [
    { id: 'upid', header: 'UPID', fit: 'id', cell: (entry) => textCell(entry.data, 'upid', true), sort: 'text', sortValue: TASK_TEXT },
    { id: 'node', header: 'Node', fit: 'fixed', width: 120, cell: (entry) => textCell(entry.data, 'node'), sort: 'text', sortValue: (entry) => String(entry.data.node ?? '') },
    { id: 'type', header: 'Type', fit: 'fixed', width: 140, cell: (entry) => textCell(entry.data, 'type'), sort: 'text', sortValue: (entry) => String(entry.data.type ?? '') },
    { id: 'user', header: 'User', fit: 'flex', cell: (entry) => textCell(entry.data, 'user'), sort: 'text', sortValue: (entry) => String(entry.data.user ?? '') },
    { id: 'status', header: 'Status', fit: 'fixed', width: 120, cell: (entry) => taskStatusCell(entry.data), sort: 'text', sortValue: (entry) => taskResult(entry.data) },
    { id: 'starttime', header: 'Start', fit: 'fixed', width: 160, cell: (entry) => timeCell(entry.data, 'starttime'), sort: 'number', sortValue: (entry) => numberOf(entry.data.starttime) },
    { id: 'endtime', header: 'End', fit: 'fixed', width: 160, cell: (entry) => (numberOf(entry.data.endtime) === undefined ? none() : timeCell(entry.data, 'endtime')), sort: 'number', sortValue: (entry) => numberOf(entry.data.endtime) },
  ],
};

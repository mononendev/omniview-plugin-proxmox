import { formatUnit, type StatusRole } from '@omniviewdev/kit';

/** A native Proxmox API object, passed through unmodified by the backend. */
export type NativeObject = Record<string, unknown>;

/** A Proxmox `/cluster/resources` entry; `id` is Proxmox's cluster-unique ID. */
export type ProxmoxObject = NativeObject & { id: string };

/** Value of a possibly dotted field. */
export function fieldValue(data: NativeObject, field: string): unknown {
  let value: unknown = data;
  for (const part of field.split('.')) {
    if (typeof value !== 'object' || value === null) return undefined;
    value = (value as NativeObject)[part];
  }
  return value;
}

export function present(value: unknown): boolean {
  return value !== undefined && value !== null && value !== '';
}

/** A value as text: lists joined, objects as JSON, nothing as ''. */
export function stringify(value: unknown): string {
  if (!present(value)) return '';
  if (Array.isArray(value)) return value.map(stringify).join(', ');
  if (typeof value === 'object') return JSON.stringify(value);
  return String(value);
}

/** A finite number, else undefined. */
export function numberOf(value: unknown): number | undefined {
  return typeof value === 'number' && Number.isFinite(value) ? value : undefined;
}

const BYTE_UNITS = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'];

export function formatBytes(bytes: number): string {
  let value = bytes;
  let unit = 0;
  while (Math.abs(value) >= 1024 && unit < BYTE_UNITS.length - 1) {
    value /= 1024;
    unit += 1;
  }
  // Rates (bytes/s averaged by Proxmox) are fractional; whole bytes are enough.
  return `${unit === 0 ? Math.round(value) : value.toFixed(1)} ${BYTE_UNITS[unit]}`;
}

/** `12d 4h`, `3h 20m`, `45m`; under a minute is `<1m`. */
export function formatDuration(seconds: number): string {
  const days = Math.floor(seconds / 86400);
  const hours = Math.floor((seconds % 86400) / 3600);
  const minutes = Math.floor((seconds % 3600) / 60);
  if (days > 0) return `${days}d ${hours}h`;
  if (hours > 0) return `${hours}h ${minutes}m`;
  return minutes > 0 ? `${minutes}m` : '<1m';
}

/** `45.2%` of a 0–1 fraction, as the kit writes it beside a usage bar: the one form of a percentage in the plugin. */
export function formatPercent(fraction: number): string {
  return formatUnit(fraction, 'ratio');
}

/** Proxmox and Ceph status values. Anything else is informational. */
const ROLE_BY_VALUE: Readonly<Record<string, StatusRole>> = {
  online: 'healthy',
  running: 'running',
  available: 'healthy',
  offline: 'error',
  stopped: 'stopped',
  paused: 'attention',
  suspended: 'attention',
  unknown: 'attention',
  // Ceph health, OSDs, managers and metadata servers.
  HEALTH_OK: 'healthy',
  HEALTH_WARN: 'attention',
  HEALTH_ERR: 'error',
  up: 'healthy',
  down: 'error',
  active: 'healthy',
  standby: 'info',
  'up:active': 'healthy',
  'up:standby': 'info',
  'up:standby-replay': 'info',
  // Task end states.
  OK: 'healthy',
};

/** The status role of a status value. */
export function statusRole(value: unknown): StatusRole {
  const text = stringify(value);
  if (text === '') return 'info';
  return ROLE_BY_VALUE[text] ?? (text.startsWith('WARNINGS') ? 'attention' : 'info');
}

/** Rows with no text: the id the backend knows an object by. */
export function nameOfGuest(data: NativeObject, id: string): string {
  const { name, vmid } = data;
  if (present(vmid)) return present(name) ? `${stringify(name)} (${stringify(vmid)})` : stringify(vmid);
  return id;
}

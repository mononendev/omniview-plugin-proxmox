// What the node's host views answer (`host-processes`, `host-services`, `host-sockets`, `host-drives`, and a guest's `host-view`), read into rows. The backend names a process by its PID together with
// its start token and reads its guest from that same record's control group; this file only picks fields. A missing value stays missing.

import { brokerOf, type BrokerView } from '../broker/state';
import { numberOf } from '../utils/format';

type Json = Readonly<Record<string, unknown>>;
const object = (value: unknown): Json => (typeof value === 'object' && value !== null && !Array.isArray(value) ? (value as Json) : {});
const list = (value: unknown): readonly Json[] => (Array.isArray(value) ? value.map(object) : []);
const text = (value: unknown): string => (typeof value === 'string' ? value : '');
const optionalText = (value: unknown): string | undefined => (typeof value === 'string' && value !== '' ? value : undefined);

/** A guest as a host row names it: `qemu/300`. */
export type GuestRef = { readonly id: string; readonly type: string; readonly vmid: number };

function guestOf(value: unknown): GuestRef | undefined {
  const g = object(value);
  const vmid = numberOf(g.vmid);
  return text(g.id) === '' || vmid === undefined ? undefined : { id: text(g.id), type: text(g.type), vmid };
}

export type ProcessRow = {
  readonly id: string;
  readonly pid: number;
  readonly name: string;
  readonly state: string;
  readonly user: string;
  readonly rssBytes?: number | undefined;
  readonly threads?: number | undefined;
  readonly cpuSeconds?: number | undefined;
  /** CPUs used over the answer's CPU window, from two of the broker's reads: 1 is one CPU fully busy. */
  readonly cpuCores?: number | undefined;
  readonly started?: string | undefined;
  readonly group?: string | undefined;
  readonly guest?: GuestRef | undefined;
  readonly commandLine?: string | undefined;
};

export type ServiceRow = { readonly name: string; readonly description: string; readonly active: string; readonly sub: string; readonly mainPid?: number | undefined; readonly lastExitStatus?: number | undefined };

export type SocketRow = {
  readonly id: string;
  readonly protocol: string;
  readonly local: string;
  readonly remote: string;
  readonly state: string;
  /** At most four owners; `moreOwners` counts the rest. A guest is its id, `lxc/201`. */
  readonly owners: ReadonlyArray<{ readonly pid: number; readonly name?: string | undefined; readonly guest?: string | undefined }>;
  readonly moreOwners: number;
};

export type DriveRow = {
  readonly name: string;
  readonly sizeBytes?: number | undefined;
  readonly virtual: boolean;
  readonly volume?: string | undefined;
  readonly vmid?: number | undefined;
  readonly path?: string | undefined;
  readonly drive?: string | undefined;
  readonly shelf?: string | undefined;
  readonly slot?: string | undefined;
  readonly fault: boolean;
};

export type InterfaceRow = { readonly name: string; readonly up: boolean; readonly bridge?: string | undefined; readonly device?: string | undefined; readonly mac?: string | undefined; readonly rxBytes?: number | undefined; readonly txBytes?: number | undefined };

export type ThreadRow = { readonly tid: number; readonly name: string; readonly kind: string; readonly vcpu?: number | undefined; readonly cpuSeconds?: number | undefined; readonly state?: string | undefined };

/**
 * What every view answer carries beside its rows: a view shows at most 2,000 rows, those that matter first, so `shown` of `matched` says how many of the rows its filter matched it shows.
 */
export type ViewHeader = {
  readonly time?: string | undefined;
  readonly limitations: readonly string[];
  readonly partial: boolean;
  readonly shown?: number | undefined;
  readonly matched?: number | undefined;
};

export function headerOf(answer: unknown): ViewHeader {
  const a = object(answer);
  return {
    time: optionalText(a.time),
    limitations: Array.isArray(a.limitations) ? a.limitations.filter((l): l is string => typeof l === 'string') : [],
    partial: a.partial === true,
    shown: numberOf(a.shown),
    matched: numberOf(a.matched),
  };
}

export function processesOf(value: unknown): readonly ProcessRow[] {
  return list(value).map((p) => ({
    id: text(p.id),
    pid: numberOf(p.pid) ?? 0,
    name: text(p.name),
    state: text(p.state),
    user: text(p.user),
    rssBytes: numberOf(p.rssBytes),
    threads: numberOf(p.threads),
    cpuSeconds: numberOf(p.cpuSeconds),
    cpuCores: numberOf(p.cpuCores),
    started: optionalText(p.started),
    group: optionalText(p.group),
    guest: guestOf(p.guest),
    commandLine: optionalText(p.commandLine),
  }));
}

export function servicesOf(value: unknown): readonly ServiceRow[] {
  return list(value).map((s) => ({ name: text(s.name), description: text(s.description), active: text(s.active), sub: text(s.sub), mainPid: numberOf(s.mainPid), lastExitStatus: numberOf(s.lastExitStatus) }));
}

export function socketsOf(value: unknown): readonly SocketRow[] {
  return list(value).map((s) => ({
    id: text(s.id),
    protocol: text(s.protocol),
    local: text(s.local),
    remote: text(s.remote),
    state: text(s.state),
    owners: list(s.owners).map((o) => ({ pid: numberOf(o.pid) ?? 0, name: optionalText(o.name), guest: optionalText(o.guest) })),
    moreOwners: numberOf(s.moreOwners) ?? 0,
  }));
}

export function drivesOf(value: unknown): readonly DriveRow[] {
  return list(value).map((d) => {
    const drive = object(d.drive);
    const slot = object(d.slot);
    const driveText = [text(drive.vendor), text(drive.model), text(drive.serial)].filter(Boolean).join(' ');
    const slotText = optionalText(slot.label) ?? (numberOf(slot.slot) === undefined ? undefined : `slot ${numberOf(slot.slot)}`);
    return {
      name: text(d.name),
      sizeBytes: numberOf(d.sizeBytes),
      virtual: d.virtual === true,
      volume: optionalText(d.volume),
      vmid: numberOf(d.vmid),
      path: optionalText(d.path),
      drive: driveText === '' ? undefined : driveText,
      shelf: optionalText(slot.shelf),
      slot: slotText,
      fault: slot.fault === true,
    };
  });
}

export function interfacesOf(value: unknown): readonly InterfaceRow[] {
  return list(value).map((i) => ({ name: text(i.name), up: i.up === true, bridge: optionalText(i.bridge), device: optionalText(i.device), mac: optionalText(i.mac), rxBytes: numberOf(i.rxBytes), txBytes: numberOf(i.txBytes) }));
}

export function threadsOf(value: unknown): { readonly note?: string | undefined; readonly rows: readonly ThreadRow[]; readonly byKind: Readonly<Record<string, number>> } {
  const t = object(value);
  const byKind: Record<string, number> = {};
  for (const [kind, n] of Object.entries(object(t.byKind))) {
    const count = numberOf(n);
    if (count !== undefined) byKind[kind] = count;
  }
  return {
    note: optionalText(t.note),
    rows: list(t.threads).map((r) => ({ tid: numberOf(r.tid) ?? 0, name: text(r.name), kind: text(r.kind), vcpu: numberOf(r.vcpu), cpuSeconds: numberOf(r.cpuSeconds), state: optionalText(r.state) })),
    byKind,
  };
}

/** Why there are no rows: the broker is off, not bundled or did not start. */
export function unavailableOf(answer: unknown): { readonly state: string; readonly title: string; readonly message: string; readonly needsRetry: boolean; readonly retryAt?: string | undefined; readonly broker: BrokerView } | undefined {
  const a = object(answer);
  if (a.available === true) return undefined;
  const failure = object(a.failure);
  const broker = object(a.broker);
  return {
    state: text(broker.state) || 'off',
    title: text(failure.title) || 'No host view',
    message: [text(failure.message), text(failure.suggestion)].filter(Boolean).join(' '),
    needsRetry: broker.needsRetry === true,
    retryAt: optionalText(broker.retryAt),
    broker: brokerOf(a.broker),
  };
}

/** The broker of an answer that has rows: what the node keeps of it, for the line under the filters. */
export function brokerOfAnswer(answer: unknown): BrokerView {
  return brokerOf(object(answer).broker);
}

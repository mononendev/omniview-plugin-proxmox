// What the `live` action answers for a node or a guest, read into what the Live tab shows, and the short history the tab keeps while it is open. The values are the broker's samples with the
// node's own time; they are a series of their own and never drawn into the RRD history of the Metrics tab. A new broker run (another instance) starts the history again: no line crosses a restart.

import { brokerOf, type BrokerView } from '../broker/state';
import { numberOf } from '../utils/format';

/** Why there are no values, in the backend's words. */
export type LiveFailure = { readonly title: string; readonly message: string; readonly suggestion: string };

export type DiskRow = {
  readonly name: string;
  readonly readBytesPerSecond?: number | undefined;
  readonly writeBytesPerSecond?: number | undefined;
  readonly readsPerSecond?: number | undefined;
  readonly writesPerSecond?: number | undefined;
  readonly readLatencySeconds?: number | undefined;
  readonly writeLatencySeconds?: number | undefined;
  readonly busy?: number | undefined;
};

export type LinkRow = {
  readonly name: string;
  readonly up: boolean;
  readonly speedBitsPerSecond?: number | undefined;
  readonly rxBytesPerSecond?: number | undefined;
  readonly txBytesPerSecond?: number | undefined;
  /** Errors and drops in the interval since the previous sample. */
  readonly errors?: number | undefined;
  readonly drops?: number | undefined;
};

export type SensorRow = { readonly id: string; readonly chip: string; readonly label: string; readonly kind: string; readonly value: number; readonly critical?: number | undefined; readonly alarm?: boolean | undefined };

export type IORow = {
  readonly device: string;
  readonly readBytesPerSecond?: number | undefined;
  readonly writeBytesPerSecond?: number | undefined;
  readonly readsPerSecond?: number | undefined;
  readonly writesPerSecond?: number | undefined;
};

/** Stall shares of wall time, 0 to 1. */
export type Pressure = Readonly<Partial<Record<'cpuSome' | 'cpuFull' | 'memorySome' | 'memoryFull' | 'ioSome' | 'ioFull', number>>>;

export type NodeLive = {
  readonly kind: 'node';
  readonly broker: BrokerView;
  readonly timeMs: number;
  readonly instance: string;
  readonly cpu: { readonly used?: number | undefined; readonly ioWait?: number | undefined; readonly steal?: number | undefined; readonly load1?: number | undefined; readonly logicalCPUs?: number | undefined };
  readonly memory: {
    readonly totalBytes?: number | undefined;
    readonly availableBytes?: number | undefined;
    readonly availableWithZfsCacheBytes?: number | undefined;
    readonly zfsCacheBytes?: number | undefined;
    readonly zfsReclaimableBytes?: number | undefined;
    readonly zfsHitRatio?: number | undefined;
    readonly swapTotalBytes?: number | undefined;
    readonly swapUsedBytes?: number | undefined;
  };
  readonly pressure: Pressure;
  readonly disks: readonly DiskRow[];
  readonly network: readonly LinkRow[];
  readonly sensors: readonly SensorRow[];
  readonly clock?: { readonly synchronized: boolean; readonly offsetSeconds?: number | undefined; readonly maxErrorSeconds?: number | undefined } | undefined;
  /** Probes the node cannot serve, with the broker's reason. */
  readonly unavailable: readonly string[];
};

export type GuestLive = {
  readonly kind: 'guest';
  readonly broker: BrokerView;
  readonly timeMs: number;
  readonly instance: string;
  readonly running: boolean;
  readonly node: string;
  readonly cpu: { readonly usedCores?: number | undefined; readonly limitCores?: number | undefined; readonly throttledPeriods?: number | undefined };
  readonly memory: {
    readonly currentBytes?: number | undefined;
    readonly maxBytes?: number | 'unlimited' | undefined;
    readonly highBytes?: number | 'unlimited' | undefined;
    readonly anonBytes?: number | undefined;
    readonly fileBytes?: number | undefined;
    readonly swapBytes?: number | undefined;
    readonly oomKills?: number | undefined;
    readonly oomKillsSinceStart?: number | undefined;
  };
  readonly tasks?: { readonly current: number; readonly max?: number | 'unlimited' | undefined } | undefined;
  readonly pressure: Pressure;
  /** False when the group's I/O accounting is off; the guest's I/O is then unknown, not zero. */
  readonly ioAvailable: boolean;
  readonly io: readonly IORow[];
};

export type LiveAnswer = { readonly kind: 'none'; readonly broker: BrokerView; readonly brokerState: string; readonly failure?: LiveFailure | undefined; readonly needsRetry: boolean; readonly retryAt?: string | undefined } | NodeLive | GuestLive;

type Json = Readonly<Record<string, unknown>>;
const object = (value: unknown): Json => (typeof value === 'object' && value !== null && !Array.isArray(value) ? (value as Json) : {});
const list = (value: unknown): readonly Json[] => (Array.isArray(value) ? value.map(object) : []);
const text = (value: unknown): string => (typeof value === 'string' ? value : '');
const limit = (value: unknown): number | 'unlimited' | undefined => (value === 'unlimited' ? 'unlimited' : numberOf(value));
const timeOf = (value: unknown): number => {
  const ms = Date.parse(text(value));
  return Number.isFinite(ms) ? ms : 0;
};

function pressureOf(value: unknown): Pressure {
  const p = object(value);
  const out: Partial<Record<keyof Pressure, number>> = {};
  for (const key of ['cpuSome', 'cpuFull', 'memorySome', 'memoryFull', 'ioSome', 'ioFull'] as const) {
    const n = numberOf(p[key]);
    if (n !== undefined) out[key] = n;
  }
  return out;
}

function failureOf(value: unknown): LiveFailure | undefined {
  const f = object(value);
  return text(f.title) === '' ? undefined : { title: text(f.title), message: text(f.message), suggestion: text(f.suggestion) };
}

/** Reads an answer of the `live` action (as JSON). */
export function liveOf(answer: unknown, kind: 'node' | 'guest'): LiveAnswer {
  const a = object(answer);
  if (a.available !== true) {
    const broker = object(a.broker);
    const retryAt = text(broker.retryAt);
    return { kind: 'none', broker: brokerOf(a.broker), brokerState: text(broker.state) || 'off', failure: failureOf(a.failure), needsRetry: broker.needsRetry === true, retryAt: retryAt === '' ? undefined : retryAt };
  }
  const memory = object(a.memory);
  const cpu = object(a.cpu);
  if (kind === 'guest') {
    const tasks = object(a.tasks);
    const io = object(a.io);
    return {
      kind: 'guest',
      broker: brokerOf(a.broker),
      timeMs: timeOf(a.time),
      instance: text(a.instance),
      running: a.running === true,
      node: text(a.node),
      cpu: { usedCores: numberOf(cpu.usedCores), limitCores: numberOf(cpu.limitCores), throttledPeriods: numberOf(cpu.throttledPeriods) },
      memory: {
        currentBytes: numberOf(memory.currentBytes),
        maxBytes: limit(memory.maxBytes),
        highBytes: limit(memory.highBytes),
        anonBytes: numberOf(memory.anonBytes),
        fileBytes: numberOf(memory.fileBytes),
        swapBytes: numberOf(memory.swapBytes),
        oomKills: numberOf(memory.oomKills),
        oomKillsSinceStart: numberOf(memory.oomKillsSinceStart),
      },
      tasks: numberOf(tasks.current) === undefined ? undefined : { current: numberOf(tasks.current) ?? 0, max: limit(tasks.max) },
      pressure: pressureOf(a.pressure),
      ioAvailable: io.available === true,
      io: list(io.devices).map((d) => ({
        device: text(d.device),
        readBytesPerSecond: numberOf(d.readBytesPerSecond),
        writeBytesPerSecond: numberOf(d.writeBytesPerSecond),
        readsPerSecond: numberOf(d.readsPerSecond),
        writesPerSecond: numberOf(d.writesPerSecond),
      })),
    };
  }
  const cache = object(memory.zfsCache);
  const clock = object(a.clock);
  return {
    kind: 'node',
    broker: brokerOf(a.broker),
    timeMs: timeOf(a.time),
    instance: text(a.instance),
    cpu: { used: numberOf(cpu.used), ioWait: numberOf(cpu.ioWait), steal: numberOf(cpu.steal), load1: numberOf(cpu.load1), logicalCPUs: numberOf(cpu.logicalCPUs) },
    memory: {
      totalBytes: numberOf(memory.totalBytes),
      availableBytes: numberOf(memory.availableBytes),
      availableWithZfsCacheBytes: numberOf(memory.availableWithZfsCacheBytes),
      zfsCacheBytes: numberOf(cache.sizeBytes),
      zfsReclaimableBytes: numberOf(cache.reclaimableBytes),
      zfsHitRatio: numberOf(cache.hitRatio),
      swapTotalBytes: numberOf(memory.swapTotalBytes),
      swapUsedBytes: numberOf(memory.swapUsedBytes),
    },
    pressure: pressureOf(a.pressure),
    disks: list(a.disks).map((d) => ({
      name: text(d.name),
      readBytesPerSecond: numberOf(d.readBytesPerSecond),
      writeBytesPerSecond: numberOf(d.writeBytesPerSecond),
      readsPerSecond: numberOf(d.readsPerSecond),
      writesPerSecond: numberOf(d.writesPerSecond),
      readLatencySeconds: numberOf(d.readLatencySeconds),
      writeLatencySeconds: numberOf(d.writeLatencySeconds),
      busy: numberOf(d.busy),
    })),
    network: list(a.network).map((l) => {
      const errors = [numberOf(l.rxErrors), numberOf(l.txErrors), numberOf(l.crcErrors)].filter((n) => n !== undefined);
      const drops = [numberOf(l.rxDrops), numberOf(l.txDrops)].filter((n) => n !== undefined);
      return {
        name: text(l.name),
        up: l.up === true,
        speedBitsPerSecond: numberOf(l.speedBitsPerSecond),
        rxBytesPerSecond: numberOf(l.rxBytesPerSecond),
        txBytesPerSecond: numberOf(l.txBytesPerSecond),
        errors: errors.length === 0 ? undefined : errors.reduce((sum, n) => sum + n, 0),
        drops: drops.length === 0 ? undefined : drops.reduce((sum, n) => sum + n, 0),
      };
    }),
    sensors: list(a.sensors).flatMap((s, index) => {
      const value = numberOf(s.value);
      if (value === undefined) return [];
      return [{ id: `${text(s.chip)}/${text(s.label)}/${index}`, chip: text(s.chip), label: text(s.label), kind: text(s.kind), value, critical: numberOf(s.critical), alarm: typeof s.alarm === 'boolean' ? s.alarm : undefined }];
    }),
    clock: Object.keys(clock).length === 0 ? undefined : { synchronized: clock.synchronized === true, offsetSeconds: numberOf(clock.offsetSeconds), maxErrorSeconds: numberOf(clock.maxErrorSeconds) },
    unavailable: Object.entries(object(a.unavailable)).map(([probe, reason]) => `${probe}: ${text(reason)}`),
  };
}

/** One sample of the history: the series' values at the node's time of measurement. A missing value is a gap, never a zero. */
export type LivePoint = { readonly timeMs: number; readonly values: Readonly<Record<string, number | null>> };

/** The history of one broker run, newest last. */
export type LiveHistory = { readonly instance: string; readonly points: readonly LivePoint[] };

/** How many samples the tab keeps: five minutes at the 2 s floor. */
export const HISTORY_POINTS = 150;

export const EMPTY_HISTORY: LiveHistory = { instance: '', points: [] };

/** The values a sample adds to the charts. */
export function pointOf(answer: NodeLive | GuestLive): LivePoint {
  if (answer.kind === 'node') {
    const { totalBytes, availableBytes, availableWithZfsCacheBytes } = answer.memory;
    return {
      timeMs: answer.timeMs,
      values: {
        cpu: answer.cpu.used ?? null,
        ioWait: answer.cpu.ioWait ?? null,
        memoryUsed: totalBytes !== undefined && availableBytes !== undefined ? totalBytes - availableBytes : null,
        memoryUsedWithoutZfsCache: totalBytes !== undefined && availableWithZfsCacheBytes !== undefined ? totalBytes - availableWithZfsCacheBytes : null,
        cpuPressure: answer.pressure.cpuSome ?? null,
        memoryPressure: answer.pressure.memorySome ?? null,
        ioPressure: answer.pressure.ioSome ?? null,
      },
    };
  }
  return {
    timeMs: answer.timeMs,
    values: {
      cores: answer.cpu.usedCores ?? null,
      memory: answer.memory.currentBytes ?? null,
      cpuPressure: answer.pressure.cpuSome ?? null,
      memoryPressure: answer.pressure.memorySome ?? null,
      ioPressure: answer.pressure.ioSome ?? null,
    },
  };
}

/** Adds a sample: a new broker run starts the history again, the same sample twice (the 2 s floor) is kept once, and only the newest HISTORY_POINTS stay. */
export function appendSample(history: LiveHistory, answer: NodeLive | GuestLive): LiveHistory {
  const points = history.instance === answer.instance ? history.points : [];
  const last = points.at(-1);
  if (answer.timeMs === 0 || (last !== undefined && last.timeMs >= answer.timeMs)) return history.instance === answer.instance ? history : { instance: answer.instance, points };
  return { instance: answer.instance, points: [...points, pointOf(answer)].slice(-HISTORY_POINTS) };
}

/** The series of one key of the history, for a chart. */
export function seriesPoints(history: LiveHistory, key: string): ReadonlyArray<{ readonly timeMs: number; readonly value: number | null }> {
  return history.points.map((point) => ({ timeMs: point.timeMs, value: point.values[key] ?? null }));
}

/** The words for each broker state when there are no values. */
export const NO_VALUES: Readonly<Record<string, string>> = {
  off: 'The cluster does not let the plugin run the broker on its nodes. Set broker: {enabled: true} in its ssh section in clusters.yaml to see live values.',
  not_bundled: 'This build of the plugin does not contain the broker.',
};

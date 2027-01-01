// The state of a node's systems broker as the backend answers it (`broker` in the answers of `live`, the host views, `ssh-state` and the broker actions), and the words for it. The words are the same in the
// Proxmox VE and the Ceph plugin: a person who uses both reads the same sentences.

import { numberOf } from '../utils/format';

export type KeptState = 'kept' | 'none' | 'foreign_version' | 'unknown';

/** What the node holds of the broker: the answer of the node itself, or `unknown` when nobody asked it. */
export type Kept = {
  readonly state: KeptState;
  readonly version: string;
  readonly size: number | undefined;
  /** This installation has a reference to the copy on the node, as the node said: only then is there something of this plugin to remove. */
  readonly ownReference: boolean;
  /** The node's own reason that the last start did not keep the copy. */
  readonly notKeptBecause: string;
};

export type BrokerFailure = { readonly class: string; readonly title: string; readonly message: string; readonly suggestion: string };

export type BrokerView = {
  readonly state: string;
  readonly version: string;
  /** The cluster's ssh.broker.keep_broker. */
  readonly keepBroker: boolean;
  /** A person canceled the start, or removed the broker; nothing starts it until they ask. */
  readonly canceled: boolean;
  /** After a removal the copy stays, because another program or computer uses it. */
  readonly usedByOthers: boolean;
  /** Why: `canceled`, `removing` or `removed`. */
  readonly stopped: string;
  readonly needsRetry: boolean;
  readonly retryAt: string | undefined;
  readonly failure: BrokerFailure | undefined;
  readonly phase: string;
  readonly bytesSent: number;
  readonly bytesTotal: number;
  readonly secondsLeft: number | undefined;
  readonly kept: Kept;
};

type Json = Readonly<Record<string, unknown>>;
const object = (value: unknown): Json => (typeof value === 'object' && value !== null && !Array.isArray(value) ? (value as Json) : {});
const text = (value: unknown): string => (typeof value === 'string' ? value : '');

function failureOf(value: unknown): BrokerFailure | undefined {
  const f = object(value);
  return text(f.title) === '' ? undefined : { class: text(f.class), title: text(f.title), message: text(f.message), suggestion: text(f.suggestion) };
}

const KEPT_STATES: ReadonlySet<string> = new Set(['kept', 'none', 'foreign_version']);

export function keptOf(value: unknown): Kept {
  const k = object(value);
  return { state: KEPT_STATES.has(text(k.state)) ? (text(k.state) as KeptState) : 'unknown', version: text(k.version), size: numberOf(k.size), ownReference: k.ownReference === true, notKeptBecause: text(k.notKeptBecause) };
}

/** Reads the `broker` of an answer. */
export function brokerOf(value: unknown): BrokerView {
  const b = object(value);
  const retryAt = text(b.retryAt);
  return {
    state: text(b.state) || 'off',
    version: text(b.version),
    keepBroker: b.keepBroker === true,
    canceled: b.canceled === true,
    usedByOthers: b.usedByOthers === true,
    stopped: text(b.stopped),
    needsRetry: b.needsRetry === true,
    retryAt: retryAt === '' ? undefined : retryAt,
    failure: failureOf(b.failure),
    phase: text(b.phase),
    bytesSent: numberOf(b.bytesSent) ?? 0,
    bytesTotal: numberOf(b.bytesTotal) ?? 0,
    secondsLeft: numberOf(b.secondsLeft),
    kept: keptOf(b.kept),
  };
}

/** Megabytes of 10^6 bytes with one decimal, as in "3.1 of 6.2 MB". */
export const megabytes = (bytes: number): string => (bytes / 1_000_000).toFixed(1);

const PHASE_WORDS: Readonly<Record<string, string>> = {
  connecting: 'Connecting to the node…',
  waiting: 'Waiting for its turn to upload the broker…',
  verifying: 'The node is unpacking and checking the broker…',
  starting: 'Starting the broker…',
};

/** What a start is doing now, while the broker starts. */
export function startingWords(b: BrokerView, silent = false): string {
  if (b.phase === 'uploading') {
    if (b.bytesTotal <= 0) return 'Uploading the broker…';
    const sent = `Uploading the broker: ${megabytes(Math.min(b.bytesSent, b.bytesTotal))} of ${megabytes(b.bytesTotal)} MB`;
    // While the node gives no answer the time left is not known: it was an estimate of an upload that may have stopped.
    if (b.secondsLeft === undefined || silent) return sent;
    return b.secondsLeft >= 90 ? `${sent}, about ${Math.round(b.secondsLeft / 60)} min left` : `${sent}, about ${b.secondsLeft} s left`;
  }
  return PHASE_WORDS[b.phase] ?? PHASE_WORDS.connecting ?? '';
}

/** The share of the upload that arrived, 0 to 100, or `indeterminate` when it is not known. */
export function uploadShare(b: BrokerView): number | 'indeterminate' {
  return b.phase === 'uploading' && b.bytesTotal > 0 ? Math.min(100, (b.bytesSent / b.bytesTotal) * 100) : 'indeterminate';
}

/** What the node keeps, in one sentence; none while it is not known. */
export const USED_BY_OTHERS = 'This plugin no longer uses the copy on the node. It stays, because another program or computer uses it.';

export function keptWords(k: Kept): string | undefined {
  switch (k.state) {
    case 'kept':
      return `Broker kept on the node: ${[k.version, k.size === undefined ? '' : `${megabytes(k.size)} MB`].filter(Boolean).join(', ')}`;
    case 'none':
      return k.notKeptBecause === '' ? 'Not kept on the node' : `Not kept on the node: ${k.notKeptBecause}`;
    case 'foreign_version':
      return 'Another version of the broker is on the node';
    default:
      return undefined;
  }
}

/** The words for a copy that this installation has no reference to: only others use it, so there is nothing of this plugin to remove. */
export const ONLY_OTHERS_USE =
  'Other programs or computers use this copy. Remove it there. If none of them exists any more, delete the directory .systems-broker-kept-v1 in the home directory of the SSH account.';

/** A copy that is there, and not this installation's. */
export const onlyOthers = (k: Kept): boolean => (k.state === 'kept' || k.state === 'foreign_version') && !k.ownReference;

/** A copy lies on the node and this installation has a reference to it, so a person may remove it. A copy that only others use is not this plugin's to remove. */
export const removable = (k: Kept): boolean => (k.state === 'kept' || k.state === 'foreign_version') && k.ownReference;

/** Whether a page that reads through the broker stops asking: nothing changes before the configuration or the person does. */
export function stopsPolling(b: BrokerView): boolean {
  return b.state === 'off' || b.state === 'not_bundled' || b.needsRetry || b.canceled;
}

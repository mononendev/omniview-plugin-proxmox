// What the node's SSH actions answer (`ssh-state`, `ssh-check-host-key`), read into what the host-key dialog shows. The backend writes every sentence; this file only picks the fields and names
// the states. Nothing here is sent anywhere: the approval goes back as the fingerprint the person saw, and the backend accepts only the key it was offered with that fingerprint.

/** A host key a dial was offered and did not accept. */
export type OfferedKey = {
  readonly node: string;
  /** The host that offered it: the node, or a jump host. */
  readonly hop: string;
  readonly jump: boolean;
  /** The network address that offered it. */
  readonly address: string;
  readonly algorithm: string;
  readonly fingerprint: string;
  /** Where an approval is written, or the file of the line a changed or revoked key conflicts with. */
  readonly knownHostsFile: string;
  readonly knownHostsLine: number;
  /** The command that prints the fingerprint on the node itself. */
  readonly verify: string;
};

/** Why the node could not be reached, in the backend's words. */
export type SSHFailure = {
  readonly class: string;
  readonly title: string;
  readonly message: string;
  readonly suggestion: string;
  readonly hostKey?: OfferedKey | undefined;
};

/** How the node is reached. */
export type SSHEndpoint = {
  readonly host: string;
  readonly port: number;
  readonly user: string;
  /** Where the address came from (`ssh_config`, `ssh section`, `cluster status`, `API URL`, `node name`) and the same in words. */
  readonly source: string;
  readonly detail: string;
  /** Why an earlier source gave nothing, such as a missing privilege. */
  readonly note: string;
  readonly jumps: readonly string[];
};

export type SSHState =
  | { readonly configured: false; readonly failure?: SSHFailure | undefined }
  | {
      readonly configured: true;
      readonly node: string;
      readonly state: string;
      readonly sessions: number;
      readonly endpoint?: SSHEndpoint | undefined;
      readonly failure?: SSHFailure | undefined;
      /** The offered key that waits for the person's approval. */
      readonly hostKey?: OfferedKey | undefined;
      readonly broker: BrokerStatus;
    };

/** The node's broker: off unless the cluster's ssh section enables it. */
export type BrokerStatus = {
  readonly state: string;
  readonly version: string;
  readonly failure?: SSHFailure | undefined;
};

const text = (value: unknown): string => (typeof value === 'string' ? value : '');
const count = (value: unknown): number => (typeof value === 'number' && Number.isFinite(value) ? value : 0);
const object = (value: unknown): Readonly<Record<string, unknown>> | undefined => (typeof value === 'object' && value !== null && !Array.isArray(value) ? (value as Record<string, unknown>) : undefined);

export function offeredKeyOf(value: unknown): OfferedKey | undefined {
  const key = object(value);
  if (key === undefined || text(key.fingerprint) === '') return undefined;
  return {
    node: text(key.node),
    hop: text(key.hop),
    jump: key.jump === true,
    address: text(key.address),
    algorithm: text(key.algorithm),
    fingerprint: text(key.fingerprint),
    knownHostsFile: text(key.knownHostsFile),
    knownHostsLine: count(key.knownHostsLine),
    verify: text(key.verify),
  };
}

function failureOf(value: unknown): SSHFailure | undefined {
  const failure = object(value);
  if (failure === undefined) return undefined;
  return { class: text(failure.class), title: text(failure.title), message: text(failure.message), suggestion: text(failure.suggestion), hostKey: offeredKeyOf(failure.hostKey) };
}

function endpointOf(value: unknown): SSHEndpoint | undefined {
  const endpoint = object(value);
  if (endpoint === undefined) return undefined;
  const jumps = Array.isArray(endpoint.jumps) ? endpoint.jumps.filter((jump): jump is string => typeof jump === 'string') : [];
  return {
    host: text(endpoint.host),
    port: count(endpoint.port),
    user: text(endpoint.user),
    source: text(endpoint.source),
    detail: text(endpoint.detail),
    note: text(endpoint.note),
    jumps,
  };
}

/** Reads an answer of `ssh-state` or `ssh-check-host-key` (as JSON). */
export function sshStateOf(answer: unknown): SSHState {
  const state = object(answer) ?? {};
  if (state.configured !== true) return { configured: false, failure: failureOf(state.failure) };
  return {
    configured: true,
    node: text(state.node),
    state: text(state.state),
    sessions: count(state.sessions),
    endpoint: endpointOf(state.endpoint),
    failure: failureOf(state.failure),
    hostKey: offeredKeyOf(state.hostKey),
    broker: brokerOf(state.broker),
  };
}

function brokerOf(value: unknown): BrokerStatus {
  const broker = object(value) ?? {};
  return { state: text(broker.state) || 'off', version: text(broker.version), failure: failureOf(broker.failure) };
}

/** The words for each state of a node's broker. */
export const BROKER_LABELS: Readonly<Record<string, string>> = {
  off: 'Off (ssh.broker.enabled is not set)',
  not_bundled: 'Not bundled in this build of the plugin',
  idle: 'Not running; starts when a view needs it',
  starting: 'Starting',
  ready: 'Running',
  failed: 'Did not start',
  lost: 'Stopped',
};

/** The words for each state of a node's SSH connection. */
export const STATE_LABELS: Readonly<Record<string, string>> = {
  idle: 'Not connected',
  connecting: 'Connecting',
  connected: 'Connected',
  host_key_unknown: 'Host key not approved',
  failed: 'Failed',
  lost: 'Connection lost',
};

/** `user@host:port`, with the jump hosts it goes through. */
export function endpointText(endpoint: SSHEndpoint): string {
  const host = endpoint.host.includes(':') ? `[${endpoint.host}]` : endpoint.host;
  return `${endpoint.user}@${host}:${endpoint.port}`;
}

/** The sentence that says how to compare the fingerprint on the node itself, out of band. */
export function compareText(key: OfferedKey): string {
  const where = key.jump ? `a local login on the ${key.hop}` : "the node's own console (⋯ › Open shell with › Console (API), or a local login)";
  return `On ${where}, run ${key.verify} and approve only if it prints ${key.fingerprint}.`;
}

/** A changed, revoked or refused key: the dialog shows it and offers no approval. */
export const REFUSED_CLASSES: ReadonlySet<string> = new Set(['host_key_changed', 'host_key_revoked', 'host_key_refused']);

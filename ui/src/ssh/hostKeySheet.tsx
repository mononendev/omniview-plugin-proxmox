import { FormActions, KeyValue, Notice, Sheet, Stack, Text, type KeyValueRow } from '@omniviewdev/kit';
import { callAction, jsonToValue, parseAppError, runAction, valueToJSON } from '@omniviewdev/runtime/ui/v2';
import { useCallback, useEffect, useState } from 'react';

import { useBrokerChanged } from '../broker/events';
import { KeptSection } from '../broker/keptSection';
import { PLUGIN_ID } from '../constants';
import type { Entry } from '../data/entries';

import { BROKER_LABELS, compareText, endpointText, REFUSED_CLASSES, sshStateOf, STATE_LABELS, type OfferedKey, type SSHState } from './hostKey';

export type HostKeySheetProps = {
  readonly entry: Entry;
  readonly onClose: () => void;
};

type Read = { readonly state: 'loading' } | { readonly state: 'ready'; readonly ssh: SSHState } | { readonly state: 'failed'; readonly message: string };

/**
 * The SSH host key of one node, in a kit sheet: how the node is reached and where its address came from, the key it offered when one waits for approval, and how to compare that key on the node's own
 * console. Check host key connects (the person asked for it); Trust this key asks the backend to append exactly the key it was offered with the fingerprint shown, and the host asks once more in its own
 * confirmation window. A changed, revoked or refused key is shown and never offered for approval. The actions are for people only: the backend hides them from agents.
 */
export function HostKeySheet({ entry, onClose }: HostKeySheetProps) {
  // Held from the first render: the node list is delivered again on every poll, with new records for the same node.
  const [target] = useState(() => ({ route: entry.record.route, reference: entry.record.record.reference }));
  const [read, setRead] = useState<Read>({ state: 'loading' });
  const [busy, setBusy] = useState<'check' | 'trust' | undefined>();
  const [error, setError] = useState<string>();
  const [trusted, setTrusted] = useState<string>();

  const [round, setRound] = useState(0);
  useBrokerChanged(target.route.connection, String(entry.data.node ?? entry.id), useCallback(() => setRound((n) => n + 1), []));
  useEffect(() => {
    const abort = new AbortController();
    callAction({ pluginID: PLUGIN_ID, request: { route: target.route, action: 'ssh-state', input: jsonToValue({}), reference: target.reference }, signal: abort.signal })
      .then((answer) => {
        if (!abort.signal.aborted) setRead({ state: 'ready', ssh: sshStateOf(valueToJSON(answer)) });
      })
      .catch((failure: unknown) => {
        if (!abort.signal.aborted) setRead({ state: 'failed', message: parseAppError(failure).detail });
      });
    return () => abort.abort();
  }, [target, round]);

  const check = async () => {
    setBusy('check');
    setError(undefined);
    setTrusted(undefined);
    try {
      const answer = await callAction({ pluginID: PLUGIN_ID, request: { route: target.route, action: 'ssh-check-host-key', input: jsonToValue({}), reference: target.reference } });
      setRead({ state: 'ready', ssh: sshStateOf(valueToJSON(answer)) });
    } catch (failure) {
      setError(parseAppError(failure).detail);
    } finally {
      setBusy(undefined);
    }
  };

  const trust = async (key: OfferedKey) => {
    setBusy('trust');
    setError(undefined);
    const outcome = await runAction({ pluginID: PLUGIN_ID, request: { route: target.route, action: 'ssh-trust-host-key', input: jsonToValue({ fingerprint: key.fingerprint }), reference: target.reference } });
    setBusy(undefined);
    if (outcome.status === 'ok') {
      setTrusted(`The ${key.algorithm} key ${key.fingerprint} of ${key.hop} was added to ${key.knownHostsFile}. Open the shell again.`);
      setRead((previous) => (previous.state === 'ready' && previous.ssh.configured ? { state: 'ready', ssh: { ...previous.ssh, state: 'idle', hostKey: undefined, failure: undefined } } : previous));
    } else if (outcome.status === 'error') {
      setError(outcome.message);
    }
    // `cancelled` and `denied` change nothing: the person (or the host) said no.
  };

  const name = String(entry.data.node ?? entry.id);
  let body;
  let pending: OfferedKey | undefined;
  if (read.state === 'loading') {
    body = <Notice tone="info" live="status">Reading the SSH state…</Notice>;
  } else if (read.state === 'failed') {
    body = <Notice tone="error" title="Could not read the SSH state">{read.message}</Notice>;
  } else if (!read.ssh.configured) {
    body = <Notice tone="info" title={read.ssh.failure?.title ?? 'SSH not configured'}>{[read.ssh.failure?.message, read.ssh.failure?.suggestion].filter(Boolean).join(' ')}</Notice>;
  } else {
    const ssh = read.ssh;
    pending = ssh.hostKey;
    const refused = ssh.failure !== undefined && REFUSED_CLASSES.has(ssh.failure.class) ? ssh.failure : undefined;
    const reach: KeyValueRow[] = [
      { label: 'State', value: STATE_LABELS[ssh.state] ?? ssh.state },
      { label: 'Address', value: ssh.endpoint === undefined ? undefined : endpointText(ssh.endpoint), mono: true },
      { label: 'Address from', value: ssh.endpoint?.detail },
      ...(ssh.endpoint !== undefined && ssh.endpoint.jumps.length > 0 ? [{ label: 'Through', value: ssh.endpoint.jumps.join(' → '), mono: true }] : []),
      ...(ssh.sessions > 0 ? [{ label: 'Shells', value: String(ssh.sessions) }] : []),
      { label: 'Broker', value: [BROKER_LABELS[ssh.broker.state] ?? ssh.broker.state, ssh.broker.version].filter(Boolean).join(', ') },
      ...(ssh.broker.failure === undefined ? [] : [{ label: 'Broker problem', value: [ssh.broker.failure.title, ssh.broker.failure.message, ssh.broker.failure.suggestion].filter(Boolean).join(': ') }]),
    ];
    const shown = pending ?? refused?.hostKey;
    body = (
      <Stack gap={12}>
        {ssh.endpoint?.note ? <Notice tone="warning">{ssh.endpoint.note}</Notice> : null}
        <KeyValue rows={reach} />
        {ssh.broker.state === 'off' || ssh.broker.state === 'not_bundled' ? null : <KeptSection target={target} node={String(entry.data.node ?? entry.id)} />}
        {shown === undefined ? null : (
          <KeyValue
            rows={[
              { label: 'Offered by', value: shown.hop },
              { label: 'From address', value: shown.address, mono: true },
              { label: 'Key type', value: shown.algorithm, mono: true },
              { label: 'Fingerprint', value: shown.fingerprint, mono: true },
              { label: pending === undefined ? 'Recorded in' : 'Will be added to', value: shown.knownHostsLine > 0 ? `${shown.knownHostsFile}, line ${shown.knownHostsLine}` : shown.knownHostsFile, mono: true },
            ]}
          />
        )}
        {pending === undefined ? null : (
          <Notice tone="warning" title="Compare before you trust">
            {compareText(pending)}
          </Notice>
        )}
        {refused === undefined ? null : (
          <Notice tone="error" title={refused.title}>
            {`${refused.message} ${refused.suggestion}`}
          </Notice>
        )}
        {ssh.failure !== undefined && refused === undefined && ssh.failure.class !== 'host_key_unknown' ? (
          <Notice tone="error" title={ssh.failure.title}>
            {`${ssh.failure.message} ${ssh.failure.suggestion}`}
          </Notice>
        ) : null}
        {pending === undefined && refused === undefined && ssh.state !== 'connected' ? (
          <Text tone="muted">Check host key connects to the node to read the key it offers. Nothing is trusted until you approve it.</Text>
        ) : null}
        {trusted === undefined ? null : (
          <Notice tone="success" live="status">
            {trusted}
          </Notice>
        )}
        {error === undefined ? null : (
          <Notice tone="error" live="alert">
            {error}
          </Notice>
        )}
      </Stack>
    );
  }

  const ready = read.state === 'ready' && read.ssh.configured;
  const primary =
    pending !== undefined
      ? { label: 'Trust this key', icon: 'shield-check' as const, onSelect: () => void trust(pending), busy: busy === 'trust', ...(busy === undefined ? {} : { disabledReason: 'Working…' }) }
      : {
          label: 'Check host key',
          icon: 'fingerprint' as const,
          onSelect: () => void check(),
          busy: busy === 'check',
          ...(!ready ? { disabledReason: 'SSH is not available for this cluster' } : busy === undefined ? {} : { disabledReason: 'Working…' }),
        };

  return (
    <Sheet
      title={`SSH host key of ${name}`}
      icon="key-round"
      size="standard"
      meta="Compare the key on the node's own console before you trust it."
      onClose={onClose}
      // Close takes the focus when the dialog opens and again when a key is offered (the lane is made anew), so Enter never trusts a key: the Trust button sits where Check host key was.
      footer={<FormActions key={pending === undefined ? 'check' : 'trust'} autoFocus="cancel" primary={primary} cancel={{ label: 'Close', onSelect: onClose }} />}
    >
      {body}
    </Sheet>
  );
}

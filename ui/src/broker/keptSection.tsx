import { Button, Notice, Stack, Text } from '@omniviewdev/kit';
import { callAction, jsonToValue, parseAppError, runAction, valueToJSON } from '@omniviewdev/runtime/ui/v2';
import { useCallback, useEffect, useRef, useState } from 'react';

import { PLUGIN_ID } from '../constants';
import type { Entry } from '../data/entries';

import { announceBrokerChange, useBrokerChanged } from './events';
import { brokerOf, keptWords, ONLY_OTHERS_USE, onlyOthers, removable, USED_BY_OTHERS, type BrokerView } from './state';

export type KeptTarget = { readonly route: Entry['record']['route']; readonly reference: Entry['record']['record']['reference'] };

type Read = { readonly state: 'loading' } | { readonly state: 'ready'; readonly broker: BrokerView; readonly failure?: string | undefined };

const failureText = (answer: unknown): string | undefined => {
  const failure = (typeof answer === 'object' && answer !== null ? (answer as Record<string, unknown>).failure : undefined) as Record<string, unknown> | undefined;
  if (failure === undefined || typeof failure.title !== 'string') return undefined;
  return [failure.title, failure.message, failure.suggestion].filter((part): part is string => typeof part === 'string' && part !== '').join(': ');
};

/**
 * What the node keeps of the broker, in the broker section of the node's page. The node is asked once when a person opens the section, and again when they ask; never by a timer. A copy that lies on the node can be
 * removed by the person, also when `keep_broker` is off and the copy is left from an earlier time. The removal asks for the person's confirmation, and no agent is offered it.
 */
export function KeptSection({ target, node }: { readonly target: KeptTarget; readonly node: string }) {
  const [read, setRead] = useState<Read>({ state: 'loading' });
  const [round, setRound] = useState(0);
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState<{ readonly tone: 'error' | 'success'; readonly text: string } | undefined>(undefined);

  // A second open dialog of the node asks again when the first removed the copy.
  const announcing = useRef(false);
  useBrokerChanged(
    target.route.connection,
    node,
    useCallback(() => {
      if (!announcing.current) setRound((n) => n + 1);
    }, []),
  );
  useEffect(() => {
    const abort = new AbortController();
    callAction({ pluginID: PLUGIN_ID, request: { route: target.route, action: 'broker-kept', input: jsonToValue({}), reference: target.reference }, signal: abort.signal })
      .then((value) => {
        if (abort.signal.aborted) return;
        const answer = valueToJSON(value);
        setRead({ state: 'ready', broker: brokerOf((answer as Record<string, unknown>).broker), failure: failureText(answer) });
      })
      .catch((failure: unknown) => {
        if (!abort.signal.aborted) setMessage({ tone: 'error', text: parseAppError(failure).detail });
        if (!abort.signal.aborted) setRead({ state: 'ready', broker: brokerOf(undefined) });
      });
    return () => abort.abort();
  }, [target, round]);

  const remove = async () => {
    setBusy(true);
    setMessage(undefined);
    const outcome = await runAction({ pluginID: PLUGIN_ID, request: { route: target.route, action: 'broker-remove-kept', input: jsonToValue({}), reference: target.reference } });
    setBusy(false);
    if (outcome.status === 'ok') {
      const broker = brokerOf((valueToJSON(outcome.value) as Record<string, unknown>).broker);
      setRead({ state: 'ready', broker });
      setMessage({
        tone: 'success',
        text: broker.stopped === 'removal_unknown'
          ? 'It is not known if the copy was removed from the node: the node did not answer in time. Ask the node again. The broker stays stopped on this node until you press Try again on a page that needs it.'
          : broker.stopped === 'removed_unchecked'
          ? 'Removed from the node. The check afterwards got no answer, so what the node keeps is not known; ask the node again. The broker stays stopped on this node until you press Try again on a page that needs it.'
          : broker.usedByOthers
          ? 'Removed this plugin’s reference. The broker stays stopped on this node until you press Try again on a page that needs it.'
          : `${keptWords(broker.kept) ?? 'Removed from the node.'}. You removed it: the broker stays stopped on this node until you press Try again on a page that needs it.`,
      });
      // The dialog that removed it has the answer of the removal; the others ask again.
      announcing.current = true;
      announceBrokerChange({ connection: target.route.connection, node });
      announcing.current = false;
    } else if (outcome.status === 'error') {
      setMessage({ tone: 'error', text: outcome.message });
    }
    // `cancelled` and `denied` change nothing: the person (or the host) said no.
  };

  if (read.state === 'loading') return <Notice tone="info" live="status">Asking the node what it keeps of the broker…</Notice>;
  const words = read.broker.usedByOthers ? USED_BY_OTHERS : keptWords(read.broker.kept);
  const leftOver = !read.broker.keepBroker && removable(read.broker.kept);
  return (
    <Stack gap={8}>
      {words === undefined ? <Text tone="muted">The node did not say what it keeps of the broker.</Text> : <Text>{words}</Text>}
      {read.failure === undefined ? null : <Notice tone="warning" title="The node could not be asked">{read.failure}</Notice>}
      {onlyOthers(read.broker.kept) && !read.broker.usedByOthers ? <Notice tone="info">{ONLY_OTHERS_USE}</Notice> : null}
      {leftOver ? <Notice tone="info">keep_broker is not set, so nothing new is kept on the node; the copy there is left from an earlier time.</Notice> : null}
      <Stack direction="row" gap={8} align="center">
        {removable(read.broker.kept) && !read.broker.usedByOthers ? (
          <Button size="row" icon="trash" {...(busy ? { disabledReason: 'Working…' } : {})} onClick={() => void remove()}>
            Remove from the node
          </Button>
        ) : null}
        <Button size="row" variant="ghost" icon="refresh" {...(busy ? { disabledReason: 'Working…' } : {})} onClick={() => setRound((n) => n + 1)}>
          Ask the node again
        </Button>
      </Stack>
      {message === undefined ? null : (
        <Notice tone={message.tone} live={message.tone === 'error' ? 'alert' : 'status'}>
          {message.text}
        </Notice>
      )}
    </Stack>
  );
}

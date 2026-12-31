import { Button, Notice, ProgressBar, Stack, Text } from '@omniviewdev/kit';
import { callAction, jsonToValue, parseAppError } from '@omniviewdev/runtime/ui/v2';
import { useState } from 'react';

import { PLUGIN_ID, RESOURCE_KEYS } from '../constants';
import type { Entry } from '../data/entries';

import type { ReadFailure } from './readFailure';
import { TryAgain } from './retry';
import { keptWords, startingWords, USED_BY_OTHERS, uploadShare, type BrokerView } from './state';

/**
 * A start of the broker that takes a while: over a slow link its upload alone is minutes. The page keeps asking while the plugin holds the start, shows what arrived on the node, and lets a person cancel it; leaving
 * the page for a moment does not lose the upload.
 */
export function Starting({ entry, broker, onCanceled, silentSeconds }: { readonly entry: Entry; readonly broker: BrokerView; readonly onCanceled: () => void; readonly silentSeconds?: number | undefined }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | undefined>(undefined);
  // A guest's page names its node, so that the cancel needs no answer of the API.
  const node = typeof entry.data.node === 'string' && entry.data.node !== '' && entry.type !== RESOURCE_KEYS.node ? entry.data.node : undefined;
  const cancel = async () => {
    setBusy(true);
    try {
      await callAction({ pluginID: PLUGIN_ID, request: { route: entry.record.route, action: 'broker-cancel', input: jsonToValue(node === undefined ? {} : { node }), reference: entry.record.record.reference } });
      setError(undefined);
      onCanceled();
    } catch (failure) {
      setError(parseAppError(failure).detail);
    } finally {
      setBusy(false);
    }
  };
  // A question of the page that got no answer is no result: the last known state stays, and says how long the node has been silent.
  const words = startingWords(broker, silentSeconds !== undefined) + (silentSeconds === undefined ? '' : `; no answer from the node for ${silentSeconds} s`);
  return (
    <Stack gap={8}>
      <Notice tone="info" live="status" title="The broker is starting on the node">
        {words}
      </Notice>
      <ProgressBar label="Broker upload" value={uploadShare(broker)} valueText={words} />
      <Stack direction="row" gap={8} align="center">
        <Button size="row" variant="ghost" icon="ban" {...(busy ? { disabledReason: 'Asking…' } : {})} onClick={() => void cancel()}>
          Cancel the broker upload
        </Button>
      </Stack>
      {error === undefined ? null : <Notice tone="error">{error}</Notice>}
    </Stack>
  );
}

/** A question of the page that failed: the plugin's words for the cause, whether it is asked again by itself, and a button to ask now. */
export function ReadFailureNotice({ failure, onTryAgain, title }: { readonly failure: ReadFailure; readonly onTryAgain: () => void; readonly title?: string }) {
  return (
    <Stack gap={8}>
      <Notice tone={failure.passing ? 'warning' : 'error'} live="status" {...(title === undefined ? {} : { title })}>
        {failure.passing ? `${failure.detail} It is asked again by itself.` : failure.detail}
      </Notice>
      <Button size="row" icon="refresh" onClick={onTryAgain}>
        Try again
      </Button>
    </Stack>
  );
}

/** A person canceled the start, or removed the broker: nothing starts it again until they ask. */
export function Canceled({ entry, broker, onRetried }: { readonly entry: Entry; readonly broker: BrokerView; readonly onRetried: () => void }) {
  const why =
    broker.stopped === 'removal_unknown'
      ? 'It is not known if the copy was removed from the node: the node did not answer in time. Nothing starts the broker again until you ask. Ask the node again to see what it keeps.'
      : broker.stopped === 'stopped'
        ? 'The broker is stopped at your request. Nothing starts it again until you ask.'
        : broker.stopped === 'removed_unchecked'
      ? 'You removed it from the node, but the check afterwards got no answer, so what the node keeps is not known. Nothing starts it again until you ask.'
      : broker.stopped === 'removed' && broker.usedByOthers
      ? `${USED_BY_OTHERS} Nothing starts the broker again until you ask.`
      : broker.stopped === 'removed'
        ? 'You removed it from the node. Nothing starts it again until you ask.'
      : broker.stopped === 'removing'
        ? 'It is being removed from the node. Nothing starts it again until you ask.'
        : 'You canceled its start. Nothing starts it again until you ask.';
  return (
    <Stack gap={8}>
      <Notice tone="info" title="The broker is stopped">
        {why}
      </Notice>
      <TryAgain entry={entry} onRetried={onRetried} />
    </Stack>
  );
}

/** What the node keeps of the broker, when it is known, in one line. */
export function KeptLine({ broker }: { readonly broker: BrokerView }) {
  // After a removal that left the copy, the sentence of the stopped notice says it; this line would contradict it.
  const words = broker.usedByOthers ? undefined : keptWords(broker.kept);
  return words === undefined ? null : <Text tone="muted">{words}</Text>;
}

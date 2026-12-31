import { Button, Notice, ProgressBar, Stack, Text } from '@omniviewdev/kit';
import { callAction, jsonToValue, parseAppError } from '@omniviewdev/runtime/ui/v2';
import { useState } from 'react';

import { PLUGIN_ID } from '../constants';
import type { Entry } from '../data/entries';

import { TryAgain } from './retry';
import { keptWords, startingWords, uploadShare, type BrokerView } from './state';

/**
 * A start of the broker that takes a while: over a slow link its upload alone is minutes. The page keeps asking while the plugin holds the start, shows what arrived on the node, and lets a person cancel it; leaving
 * the page for a moment does not lose the upload.
 */
export function Starting({ entry, broker, onCanceled }: { readonly entry: Entry; readonly broker: BrokerView; readonly onCanceled: () => void }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | undefined>(undefined);
  const cancel = async () => {
    setBusy(true);
    try {
      await callAction({ pluginID: PLUGIN_ID, request: { route: entry.record.route, action: 'broker-cancel', input: jsonToValue({}), reference: entry.record.record.reference } });
      setError(undefined);
      onCanceled();
    } catch (failure) {
      setError(parseAppError(failure).detail);
    } finally {
      setBusy(false);
    }
  };
  const words = startingWords(broker);
  return (
    <Stack gap={8}>
      <Notice tone="info" live="status" title="The broker is starting on the node">
        {words}
      </Notice>
      <ProgressBar label="Broker upload" value={uploadShare(broker)} valueText={words} />
      <Stack direction="row" gap={8} align="center">
        <Button size="row" variant="ghost" icon="ban" {...(busy ? { disabledReason: 'Asking…' } : {})} onClick={() => void cancel()}>
          Cancel
        </Button>
      </Stack>
      {error === undefined ? null : <Notice tone="error">{error}</Notice>}
    </Stack>
  );
}

/** A person canceled the start, or removed the broker: nothing starts it again until they ask. */
export function Canceled({ entry, onRetried }: { readonly entry: Entry; readonly onRetried: () => void }) {
  return (
    <Stack gap={8}>
      <Notice tone="info" title="The broker is stopped">
        It was stopped at your request: you canceled its start or removed it from the node. Nothing starts it again until you ask.
      </Notice>
      <TryAgain entry={entry} onRetried={onRetried} />
    </Stack>
  );
}

/** What the node keeps of the broker, when it is known, in one line. */
export function KeptLine({ broker }: { readonly broker: BrokerView }) {
  const words = keptWords(broker.kept);
  return words === undefined ? null : <Text tone="muted">{words}</Text>;
}

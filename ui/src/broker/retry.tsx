import { Button, Notice, Stack } from '@omniviewdev/kit';
import { callAction, jsonToValue, parseAppError } from '@omniviewdev/runtime/ui/v2';
import { useState } from 'react';

import { PLUGIN_ID } from '../constants';
import type { Entry } from '../data/entries';

/**
 * Try again after a failed broker start: the person's `broker-retry`, which lets the next read start the broker at once. Nothing else repeats a refused login, a refused host key or a failed upload.
 */
export function TryAgain({ entry, onRetried }: { readonly entry: Entry; readonly onRetried: () => void }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | undefined>(undefined);
  const retry = async () => {
    setBusy(true);
    try {
      await callAction({ pluginID: PLUGIN_ID, request: { route: entry.record.route, action: 'broker-retry', input: jsonToValue({}), reference: entry.record.record.reference } });
      setError(undefined);
      onRetried();
    } catch (failure) {
      setError(parseAppError(failure).detail);
    } finally {
      setBusy(false);
    }
  };
  return (
    <Stack gap={8}>
      <Button size="row" icon="refresh" {...(busy ? { disabledReason: 'Asking…' } : {})} onClick={() => void retry()}>
        Try again
      </Button>
      {error === undefined ? null : <Notice tone="error">{error}</Notice>}
    </Stack>
  );
}

/** When the backend lets a view start the broker again by itself, in the person's words. */
export function retryWords(retryAt: string | undefined, needsRetry: boolean): string | undefined {
  if (needsRetry) return 'This would fail again the same way: it is not tried again until you ask.';
  if (retryAt === undefined) return undefined;
  return `It is tried again by itself after ${new Date(retryAt).toLocaleTimeString()}.`;
}

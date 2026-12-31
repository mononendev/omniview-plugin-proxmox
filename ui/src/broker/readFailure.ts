import { parseAppError } from '@omniviewdev/runtime/ui/v2';

/** A page's question that failed: the host's words for it, and whether it may pass by itself. */
export type ReadFailure = { readonly detail: string; readonly passing: boolean };

const REFUSALS: ReadonlySet<string> = new Set(['FORBIDDEN', 'NOT_FOUND', 'INVALID_REQUEST', 'UNSUPPORTED', 'UNAUTHORIZED']);

/**
 * A failure that passes (the link, a time out, an API that cannot be reached, a busy host) is asked again by itself; a refusal (the token may not, the guest is not there, the request is wrong) is
 * not, since asking again would be refused again. What the person reads is the plugin's own sentence for the cause.
 */
export function readFailureOf(failure: unknown): ReadFailure {
  const error = parseAppError(failure);
  const refusal = error.class === 'denied' || error.class === 'invalid' || (error.code !== undefined && REFUSALS.has(error.code));
  return { detail: error.detail, passing: !refusal };
}

/** The pause before the next question after `failures` failures in a row: 2 s, 4 s, 8 s, up to a minute. */
export function pauseAfter(failures: number): number {
  return Math.min(60_000, 2_000 * 2 ** Math.max(0, failures - 1));
}

import { renderHook } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { useStartOnOpen } from './useKindRows';

function open(connection: string | undefined, phase: string) {
  const start = vi.fn(() => Promise.resolve());
  const page = renderHook((props: { connection: string | undefined; phase: string }) => useStartOnOpen(props.connection, props.phase, start), { initialProps: { connection, phase } });
  return { start, show: (next: string | undefined, now: string) => page.rerender({ connection: next, phase: now }) };
}

describe('useStartOnOpen', () => {
  it('starts a stopped connection once, when the first answer says that it is stopped', () => {
    const { start, show } = open(undefined, 'checking');
    show('east', 'checking');
    expect(start).not.toHaveBeenCalled();
    show('east', 'disconnected');
    show('east', 'connecting');
    show('east', 'disconnected');
    expect(start).toHaveBeenCalledTimes(1);
  });

  it('leaves a connection stopped that a person disconnects behind the page', () => {
    const { start, show } = open('east', 'connected');
    show('east', 'disconnected');
    expect(start).not.toHaveBeenCalled();
  });

  it('does not repeat a start that failed', () => {
    const { start, show } = open('east', 'error');
    show('east', 'checking');
    show('east', 'disconnected');
    expect(start).not.toHaveBeenCalled();
  });

  it('asks again for another connection', () => {
    const { start, show } = open('east', 'connected');
    show('west', 'disconnected');
    expect(start).toHaveBeenCalledTimes(1);
  });
});

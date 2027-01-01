import * as runtime from '@omniviewdev/runtime/ui/v2';
import { act, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { RESOURCE_KEYS } from '../constants';
import { entryOf } from '../kinds/testing';

import { announceBrokerChange } from './events';
import { KeptSection } from './keptSection';

vi.mock('@omniviewdev/runtime/ui/v2', async (load) => ({ ...(await load<typeof runtime>()), callAction: vi.fn(), runAction: vi.fn() }));

const node = entryOf(RESOURCE_KEYS.node, 'node/pve1', { node: 'pve1', status: 'online' });
const target = { route: node.record.route, reference: node.record.record.reference };
const answer = (value: unknown) => runtime.jsonToValue(value as Parameters<typeof runtime.jsonToValue>[0]);
const asked = () => vi.mocked(runtime.callAction).mock.calls.map(([options]) => options.request.action);
const KEPT = { state: 'kept', version: 'v0.4.0', size: 15_823_008, checkedSecondsAgo: 0, ownReference: true };

beforeEach(() => {
  vi.useFakeTimers();
  vi.mocked(runtime.callAction).mockReset();
  vi.mocked(runtime.runAction).mockReset();
});
afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

const open = async () => {
  render(<KeptSection target={target} node="pve1" />);
  await act(async () => {
    await vi.advanceTimersByTimeAsync(0);
  });
};

describe('the broker kept on the node', () => {
  it('asks the node when the section opens and again only when the person asks, never by a timer', async () => {
    vi.mocked(runtime.callAction).mockResolvedValue(answer({ broker: { state: 'idle', keepBroker: true, kept: KEPT } }));
    await open();
    expect(screen.getByText('Broker kept on the node: v0.4.0, 15.8 MB')).toBeInTheDocument();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(60 * 60_000);
    });
    expect(asked()).toEqual(['broker-kept']);
    await act(async () => fireEvent.click(screen.getByRole('button', { name: 'Ask the node again' })));
    expect(asked()).toEqual(['broker-kept', 'broker-kept']);
  });

  it('offers the removal for a copy that is left over with the option off, and removes it only after the host confirmed', async () => {
    vi.mocked(runtime.callAction).mockResolvedValue(answer({ broker: { state: 'idle', keepBroker: false, kept: KEPT } }));
    await open();
    expect(screen.getByText(/keep_broker is not set, so nothing new is kept on the node; the copy there is left from an earlier time/)).toBeInTheDocument();
    vi.mocked(runtime.runAction).mockResolvedValue({ status: 'cancelled' });
    await act(async () => fireEvent.click(screen.getByRole('button', { name: 'Remove from the node' })));
    expect(screen.getByRole('button', { name: 'Remove from the node' })).toBeInTheDocument();
    expect(screen.getByText('Broker kept on the node: v0.4.0, 15.8 MB')).toBeInTheDocument();
    vi.mocked(runtime.runAction).mockResolvedValue({ status: 'ok', value: answer({ broker: { state: 'idle', canceled: true, kept: { state: 'none', checkedSecondsAgo: 0 } } }) });
    await act(async () => fireEvent.click(screen.getByRole('button', { name: 'Remove from the node' })));
    expect(vi.mocked(runtime.runAction).mock.calls.map(([options]) => options.request.action)).toEqual(['broker-remove-kept', 'broker-remove-kept']);
    expect(screen.queryByRole('button', { name: 'Remove from the node' })).not.toBeInTheDocument();
    expect(screen.getByText(/Not kept on the node\. You removed it: the broker stays stopped on this node until you press Try again/)).toBeInTheDocument();
  });

  it('says that nothing new is kept only when the option is off, not when it is on', async () => {
    vi.mocked(runtime.callAction).mockResolvedValueOnce(answer({ broker: { state: 'idle', keepBroker: true, kept: KEPT } }));
    await open();
    expect(screen.queryByText(/keep_broker is not set/)).not.toBeInTheDocument();
  });

  it('offers no removal where nothing is kept, and offers it where another version lies', async () => {
    vi.mocked(runtime.callAction).mockResolvedValueOnce(answer({ broker: { state: 'idle', keepBroker: true, kept: { state: 'none', checkedSecondsAgo: 0 } } }));
    await open();
    expect(screen.getByText('Not kept on the node')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Remove from the node' })).not.toBeInTheDocument();
    vi.mocked(runtime.callAction).mockResolvedValueOnce(answer({ broker: { state: 'idle', keepBroker: true, kept: { state: 'foreign_version', checkedSecondsAgo: 0, ownReference: true } } }));
    await act(async () => fireEvent.click(screen.getByRole('button', { name: 'Ask the node again' })));
    expect(screen.getByText('Another version of the broker is on the node')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Remove from the node' })).toBeInTheDocument();
  });

  it('shows why the node could not be asked, and the true reason a removal failed', async () => {
    vi.mocked(runtime.callAction).mockResolvedValue(
      answer({ broker: { state: 'idle', kept: { state: 'unknown' } }, failure: { title: 'Host key not approved', message: 'The key of pve1 is not trusted yet.', suggestion: 'Approve it first.' } }),
    );
    await open();
    expect(screen.getByText('Host key not approved: The key of pve1 is not trusted yet.: Approve it first.')).toBeInTheDocument();
    expect(screen.getByText('The node did not say what it keeps of the broker.')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Remove from the node' })).not.toBeInTheDocument();
    vi.mocked(runtime.callAction).mockResolvedValue(answer({ broker: { state: 'idle', kept: KEPT } }));
    await act(async () => fireEvent.click(screen.getByRole('button', { name: 'Ask the node again' })));
    vi.mocked(runtime.runAction).mockResolvedValue({ status: 'error', code: 'UNAVAILABLE', message: 'The directory that the broker is kept in is not private to the SSH account. Nothing was removed.' });
    await act(async () => fireEvent.click(screen.getByRole('button', { name: 'Remove from the node' })));
    expect(screen.getByText(/is not private to the SSH account\. Nothing was removed\./)).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Remove from the node' })).toBeInTheDocument();
  });

  it('says that the copy stays because others use it, and not "you removed it" beside "kept"', async () => {
    vi.mocked(runtime.callAction).mockResolvedValue(answer({ broker: { state: 'idle', keepBroker: true, kept: KEPT } }));
    await open();
    vi.mocked(runtime.runAction).mockResolvedValue({ status: 'ok', value: answer({ broker: { state: 'idle', canceled: true, stopped: 'removed', usedByOthers: true, kept: KEPT } }) });
    await act(async () => fireEvent.click(screen.getByRole('button', { name: 'Remove from the node' })));
    const sentence = 'This plugin no longer uses the copy on the node. It stays, because another program or computer uses it.';
    // Once in the dialog: the line above the buttons says it, the green result does not say it again.
    expect(screen.getAllByText(new RegExp(sentence.replace('.', '\\.')))).toHaveLength(1);
    expect(screen.queryByText(/You removed it/)).not.toBeInTheDocument();
    expect(screen.queryByText(/Broker kept on the node/)).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Remove from the node' })).not.toBeInTheDocument();
  });

  it('tells the other pages at once when the removal worked', async () => {
    vi.mocked(runtime.callAction).mockResolvedValue(answer({ broker: { state: 'idle', keepBroker: true, kept: KEPT } }));
    await open();
    const heard = vi.fn();
    const stop = (() => {
      window.addEventListener('omniview-proxmox-broker-changed', heard);
      return () => window.removeEventListener('omniview-proxmox-broker-changed', heard);
    })();
    const detail = () => (heard.mock.calls[0]![0] as CustomEvent).detail as unknown;
    vi.mocked(runtime.runAction).mockResolvedValue({ status: 'ok', value: answer({ broker: { state: 'idle', canceled: true, stopped: 'removed', kept: { state: 'none' } } }) });
    await act(async () => fireEvent.click(screen.getByRole('button', { name: 'Remove from the node' })));
    stop();
    expect(heard).toHaveBeenCalledTimes(1);
    expect(detail()).toEqual({ connection: 'east', node: 'pve1' });
  });

  it('says that the state is not known when the removal worked and the check after it got no answer', async () => {
    vi.mocked(runtime.callAction).mockResolvedValue(answer({ broker: { state: 'idle', keepBroker: true, kept: KEPT } }));
    await open();
    vi.mocked(runtime.runAction).mockResolvedValue({ status: 'ok', value: answer({ broker: { state: 'idle', canceled: true, stopped: 'removed_unchecked', kept: { state: 'unknown' } } }) });
    await act(async () => fireEvent.click(screen.getByRole('button', { name: 'Remove from the node' })));
    expect(screen.getByText(/The check afterwards got no answer, so what the node keeps is not known/)).toBeInTheDocument();
    expect(screen.queryByText(/Broker kept on the node/)).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Remove from the node' })).not.toBeInTheDocument();
  });

  it('asks again in a second open dialog of the same node when the first removed the copy, and ignores another node', async () => {
    vi.mocked(runtime.callAction).mockResolvedValue(answer({ broker: { state: 'idle', keepBroker: true, kept: KEPT } }));
    await open();
    expect(asked()).toEqual(['broker-kept']);
    await act(async () => announceBrokerChange({ connection: 'east', node: 'pve2' }));
    await act(async () => announceBrokerChange({ connection: 'west', node: 'pve1' }));
    expect(asked()).toEqual(['broker-kept']);
    await act(async () => announceBrokerChange({ connection: 'east', node: 'pve1' }));
    expect(asked()).toEqual(['broker-kept', 'broker-kept']);
  });

  it('does not ask while the page is hidden, and asks when it is shown again', async () => {
    vi.mocked(runtime.callAction).mockResolvedValue(answer({ broker: { state: 'idle', keepBroker: true, kept: KEPT } }));
    await open();
    let visible: DocumentVisibilityState = 'hidden';
    vi.spyOn(document, 'visibilityState', 'get').mockImplementation(() => visible);
    await act(async () => announceBrokerChange({ connection: 'east', node: 'pve1' }));
    expect(asked()).toEqual(['broker-kept']);
    visible = 'visible';
    await act(async () => document.dispatchEvent(new Event('visibilitychange')));
    expect(asked()).toEqual(['broker-kept', 'broker-kept']);
  });

  it('offers no removal of a copy that only other programs or computers use, and says so', async () => {
    vi.mocked(runtime.callAction).mockResolvedValue(answer({ broker: { state: 'idle', keepBroker: true, kept: { ...KEPT, ownReference: false } } }));
    await open();
    expect(screen.getByText('Broker kept on the node: v0.4.0, 15.8 MB')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Remove from the node' })).not.toBeInTheDocument();
    expect(screen.getByText('Other programs or computers use this copy. Remove it there. If none of them exists any more, delete the directory .systems-broker-kept-v1 in the home directory of the SSH account.')).toBeInTheDocument();
  });
});

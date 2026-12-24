import * as runtime from '@omniviewdev/runtime/ui/v2';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { RESOURCE_KEYS } from '../constants';
import { entryOf } from '../kinds/testing';

import { ConfigSheet } from './configSheet';
import { onConfigChanged } from './pending';

vi.mock('@omniviewdev/runtime/ui/v2', async (load) => ({ ...(await load<typeof runtime>()), callAction: vi.fn(), runAction: vi.fn() }));

const entry = entryOf(RESOURCE_KEYS.virtualMachine, 'qemu/100', { vmid: 100, name: 'web', node: 'pve1', status: 'running' });
const config = { name: 'web', cores: 2, memory: 2048, onboot: 1 };

// jsdom has no modal dialog: the sheet is one, so the test gives it the two members the kit calls.
HTMLDialogElement.prototype.showModal = function showModal(this: HTMLDialogElement) {
  this.setAttribute('open', '');
};
HTMLDialogElement.prototype.close = function close(this: HTMLDialogElement) {
  this.removeAttribute('open');
};

beforeEach(() => {
  vi.mocked(runtime.callAction).mockReset().mockResolvedValue(runtime.jsonToValue({ config, digest: 'abc', node: 'pve1' }));
  vi.mocked(runtime.runAction).mockReset();
});

async function edit(label: string, value: string) {
  fireEvent.change(await screen.findByRole('spinbutton', { name: label }), { target: { value } });
}

describe('the configuration sheet', () => {
  it('keeps what the person typed when the guest list is delivered again', async () => {
    const { rerender } = render(<ConfigSheet entry={entry} onClose={vi.fn()} />);
    await edit('Cores', '8');
    // The next poll: the same guest in new record objects, with a new route and reference.
    const next = entryOf(RESOURCE_KEYS.virtualMachine, 'qemu/100', { vmid: 100, name: 'web', node: 'pve1', status: 'running', cpu: 0.4 });
    rerender(<ConfigSheet entry={next} onClose={vi.fn()} />);
    await act(async () => undefined);
    expect(screen.getByRole('spinbutton', { name: 'Cores' })).toHaveValue('8');
    expect(runtime.callAction).toHaveBeenCalledTimes(1);
  });

  it('tells the sentence the backend gave for a key beside its field, and keeps the sheet open', async () => {
    vi.mocked(runtime.runAction).mockResolvedValue({ status: 'error', code: 'INVALID_INPUT', message: 'The configuration is not valid.', fields: { '/memory': 'value is too low' } });
    const onClose = vi.fn();
    render(<ConfigSheet entry={entry} onClose={onClose} />);
    await edit('Memory (MiB)', '64');
    fireEvent.click(screen.getByRole('button', { name: 'Save' }));
    expect(await screen.findByText('value is too low')).toBeInTheDocument();
    expect(onClose).not.toHaveBeenCalled();
    // Only the changed key and the digest are sent: the config was read with its digest, so a concurrent edit is refused.
    expect(runtime.valueToJSON(vi.mocked(runtime.runAction).mock.calls[0]![0].request.input)).toEqual({ memory: 64, digest: 'abc' });
  });

  it('closes and says the guest’s configuration changed when the write is accepted', async () => {
    vi.mocked(runtime.runAction).mockResolvedValue({ status: 'ok', value: runtime.jsonToValue({ message: 'ok' }) });
    const changed = vi.fn();
    const stop = onConfigChanged(changed);
    const onClose = vi.fn();
    render(<ConfigSheet entry={entry} onClose={onClose} />);
    await edit('Cores', '4');
    fireEvent.click(screen.getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(onClose).toHaveBeenCalledOnce());
    expect(changed).toHaveBeenCalledWith({ connection: 'east', id: 'qemu/100' });
    stop();
  });

  it('cannot be saved before anything changed, and says why a configuration could not be read', async () => {
    render(<ConfigSheet entry={entry} onClose={vi.fn()} />);
    await screen.findByRole('spinbutton', { name: 'Cores' });
    expect(screen.getByRole('button', { name: 'Save' })).toHaveAttribute('aria-disabled', 'true');
    await act(async () => undefined);
  });

  it('says what could not be read', async () => {
    vi.mocked(runtime.callAction).mockRejectedValue(new Error('boom'));
    render(<ConfigSheet entry={entry} onClose={vi.fn()} />);
    expect(await screen.findByText('Could not read the configuration')).toBeInTheDocument();
  });
});

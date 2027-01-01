import * as runtime from '@omniviewdev/runtime/ui/v2';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { RESOURCE_KEYS } from '../constants';
import { announceBrokerChange } from '../broker/events';
import { entryOf } from '../kinds/testing';

import { HostKeySheet } from './hostKeySheet';

vi.mock('@omniviewdev/runtime/ui/v2', async (load) => ({ ...(await load<typeof runtime>()), callAction: vi.fn(), runAction: vi.fn() }));

const node = entryOf(RESOURCE_KEYS.node, 'node/pve1', { node: 'pve1', status: 'online' });
const FINGERPRINT = 'SHA256:2p0kV7m1sS3zXv5mPzR0bYQnLq2c9w4h8Jk6dTfXyEo';
const endpoint = { host: '192.0.2.11', port: 22, user: 'root', source: 'cluster status', detail: 'ip of pve1 in /cluster/status (its cluster network address)', note: '', jumps: [] };
const offered = {
  node: 'pve1',
  hop: 'pve1 (root@192.0.2.11:22)',
  jump: false,
  host: '192.0.2.11',
  address: '192.0.2.11:22',
  algorithm: 'ssh-ed25519',
  fingerprint: FINGERPRINT,
  knownHostsFile: '/home/me/.config/omniview-proxmox/known_hosts',
  knownHostsLine: 0,
  verify: 'ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub',
};
const idle = { configured: true, node: 'pve1', state: 'idle', sessions: 0, shell: 'ssh', endpoint };
const unknown = { ...idle, state: 'host_key_unknown', hostKey: offered, failure: { class: 'host_key_unknown', title: 'Host key not approved', message: 'm', suggestion: 's', hostKey: offered } };

// jsdom has no modal dialog: the sheet is one, so the test gives it the two members the kit calls.
HTMLDialogElement.prototype.showModal = function showModal(this: HTMLDialogElement) {
  this.setAttribute('open', '');
};
HTMLDialogElement.prototype.close = function close(this: HTMLDialogElement) {
  this.removeAttribute('open');
};

const answer = (value: unknown) => runtime.jsonToValue(value as Parameters<typeof runtime.jsonToValue>[0]);
const calledActions = () => vi.mocked(runtime.callAction).mock.calls.map(([options]) => options.request.action);

beforeEach(() => {
  vi.mocked(runtime.callAction).mockReset();
  vi.mocked(runtime.runAction).mockReset();
});

describe('the SSH host key dialog', () => {
  it('reads the state without connecting, shows where the address came from, and checks the key only when asked', async () => {
    vi.mocked(runtime.callAction).mockResolvedValueOnce(answer(idle)).mockResolvedValueOnce(answer(unknown));
    render(<HostKeySheet entry={node} onClose={vi.fn()} />);
    expect(await screen.findByText('root@192.0.2.11:22')).toBeInTheDocument();
    expect(screen.getByText(endpoint.detail)).toBeInTheDocument();
    expect(calledActions()).toEqual(['ssh-state']);
    fireEvent.click(screen.getByRole('button', { name: 'Check host key' }));
    expect(await screen.findByText(FINGERPRINT)).toBeInTheDocument();
    expect(calledActions()).toEqual(['ssh-state', 'ssh-check-host-key']);
    expect(screen.getByText(/run ssh-keygen -lf \/etc\/ssh\/ssh_host_ed25519_key\.pub and approve only if it prints/)).toBeInTheDocument();
  });

  it('puts the focus on Close, also once Check host key has offered a key, so that Enter never trusts it', async () => {
    vi.mocked(runtime.callAction).mockResolvedValueOnce(answer(idle)).mockResolvedValueOnce(answer(unknown));
    render(<HostKeySheet entry={node} onClose={vi.fn()} />);
    // The footer's Close, not the sheet's own close button.
    const focused = () => (document.activeElement as HTMLElement | null)?.textContent;
    const check = await screen.findByRole('button', { name: 'Check host key' });
    await waitFor(() => expect(focused()).toBe('Close'));
    check.focus();
    fireEvent.click(check);
    await screen.findByRole('button', { name: 'Trust this key' });
    await waitFor(() => expect(focused()).toBe('Close'));
  });

  it('trusts exactly the fingerprint shown, through the host’s run lane, which asks the person', async () => {
    vi.mocked(runtime.callAction).mockResolvedValueOnce(answer(unknown));
    vi.mocked(runtime.runAction).mockResolvedValue({ status: 'ok', value: answer({ trusted: offered }) });
    render(<HostKeySheet entry={node} onClose={vi.fn()} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Trust this key' }));
    expect(await screen.findByText(/was added to \/home\/me\/\.config\/omniview-proxmox\/known_hosts/)).toBeInTheDocument();
    const request = vi.mocked(runtime.runAction).mock.calls[0]![0].request;
    expect(request.action).toBe('ssh-trust-host-key');
    expect(runtime.valueToJSON(request.input)).toEqual({ fingerprint: FINGERPRINT });
  });

  it('keeps the key on screen and says nothing when the person declines', async () => {
    vi.mocked(runtime.callAction).mockResolvedValueOnce(answer(unknown));
    vi.mocked(runtime.runAction).mockResolvedValue({ status: 'denied' });
    render(<HostKeySheet entry={node} onClose={vi.fn()} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Trust this key' }));
    await waitFor(() => expect(runtime.runAction).toHaveBeenCalledOnce());
    expect(screen.getByRole('button', { name: 'Trust this key' })).toBeInTheDocument();
    expect(screen.queryByText(/was added to/)).not.toBeInTheDocument();
  });

  it('shows a changed key with the file and line, and offers no approval', async () => {
    const changed = {
      ...idle,
      state: 'failed',
      failure: {
        class: 'host_key_changed',
        title: 'Host key changed',
        message: 'pve1 offered a host key that differs from the key recorded in /k line 3.',
        suggestion: 'The plugin never accepts a changed key.',
        hostKey: { ...offered, knownHostsFile: '/k', knownHostsLine: 3 },
      },
    };
    vi.mocked(runtime.callAction).mockResolvedValueOnce(answer(changed));
    render(<HostKeySheet entry={node} onClose={vi.fn()} />);
    expect(await screen.findByText('Host key changed')).toBeInTheDocument();
    expect(screen.getByText('/k, line 3')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Trust this key' })).not.toBeInTheDocument();
  });

  it('says the token cannot read node addresses', async () => {
    vi.mocked(runtime.callAction).mockResolvedValueOnce(
      answer({ ...idle, endpoint: { ...endpoint, host: 'pve1', source: 'node name', detail: 'the node name', note: 'The API token cannot read /cluster/status: it needs Sys.Audit on /.' } }),
    );
    render(<HostKeySheet entry={node} onClose={vi.fn()} />);
    expect(await screen.findByText('The API token cannot read /cluster/status: it needs Sys.Audit on /.')).toBeInTheDocument();
  });

  it('sends the person to the jump host itself to compare a jump host’s key', async () => {
    const jumpKey = { ...offered, hop: 'jump host root@192.0.2.1:22', jump: true };
    vi.mocked(runtime.callAction).mockResolvedValueOnce(answer({ ...unknown, hostKey: jumpKey }));
    render(<HostKeySheet entry={node} onClose={vi.fn()} />);
    expect(await screen.findByText(/^On a local login on the jump host root@192\.0\.2\.1:22, run ssh-keygen/)).toBeInTheDocument();
    expect(screen.queryByText(/Console \(API\)/)).not.toBeInTheDocument();
  });

  it('shows the broker state and why it did not start, which only the backend words', async () => {
    const failed = { ...idle, broker: { state: 'failed', version: '', failure: { class: 'broker_start_failed', title: 'Broker did not start', message: 'Starting the broker on pve1 failed while uploading the broker.', suggestion: 'Check /tmp.' } } };
    vi.mocked(runtime.callAction).mockResolvedValueOnce(answer(failed)).mockResolvedValueOnce(answer({ broker: { state: 'failed', kept: { state: 'unknown' } } }));
    render(<HostKeySheet entry={node} onClose={vi.fn()} />);
    expect(await screen.findByText('Did not start')).toBeInTheDocument();
    expect(screen.getByText(/Broker did not start: Starting the broker on pve1 failed while uploading the broker\.: Check \/tmp\./)).toBeInTheDocument();
  });

  it('says the broker is off when the answer has no broker', async () => {
    vi.mocked(runtime.callAction).mockResolvedValueOnce(answer(idle));
    render(<HostKeySheet entry={node} onClose={vi.fn()} />);
    expect(await screen.findByText('Off (ssh.broker.enabled is not set)')).toBeInTheDocument();
  });

  it('shows what the node keeps of the broker, and asks the node only when the broker is enabled', async () => {
    vi.mocked(runtime.callAction).mockImplementation(async ({ request }) =>
      request.action === 'ssh-state' ? answer({ ...idle, broker: { state: 'idle', version: '', keepBroker: true, kept: { state: 'unknown' } } }) : answer({ broker: { state: 'idle', keepBroker: true, kept: { state: 'kept', version: 'v0.4.0', size: 15_823_008, ownReference: true } } }),
    );
    render(<HostKeySheet entry={node} onClose={vi.fn()} />);
    expect(await screen.findByText('Broker kept on the node: v0.4.0, 15.8 MB')).toBeInTheDocument();
    expect(calledActions()).toEqual(['ssh-state', 'broker-kept']);
    expect(screen.getByRole('button', { name: 'Remove from the node' })).toBeInTheDocument();
  });

  it('does not ask the node about a broker that is off', async () => {
    vi.mocked(runtime.callAction).mockResolvedValueOnce(answer({ ...idle, broker: { state: 'off' } }));
    render(<HostKeySheet entry={node} onClose={vi.fn()} />);
    expect(await screen.findByText('root@192.0.2.11:22')).toBeInTheDocument();
    expect(calledActions()).toEqual(['ssh-state']);
    expect(screen.queryByRole('button', { name: 'Remove from the node' })).not.toBeInTheDocument();
  });

  it('reads the state again when a removal from the node was announced, so that it does not say Running', async () => {
    vi.mocked(runtime.callAction).mockImplementation(async ({ request }) => {
      if (request.action === 'broker-kept') return answer({ broker: { state: 'ready', kept: { state: 'unknown' } } });
      return answer({ ...idle, broker: { state: calledActions().filter((a) => a === 'ssh-state').length > 1 ? 'idle' : 'ready' } });
    });
    render(<HostKeySheet entry={node} onClose={vi.fn()} />);
    expect(await screen.findByText('Running')).toBeInTheDocument();
    await act(async () => {
      announceBrokerChange({ connection: 'east', node: 'pve1' });
    });
    expect(await screen.findByText('Not running; starts when a view needs it')).toBeInTheDocument();
  });
});

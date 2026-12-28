// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { Settings } from './Settings';

beforeEach(() => vi.stubGlobal('CSS', { escape: (v: string) => v }));
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

function fixture(acceptTerms = true) {
  const state = {
    settings: {
      admins: ['admin@example.test'],
      hostname: 'gateway',
      email: 'admin@example.test',
      acceptTerms,
      connect: true,
    },
    settingsRevision: 3,
    identity: 'admin@example.test',
    tailnet: { state: 'connected', peers: [] },
    storageWarning: '',
  };
  const services = {
    revision: 7,
    routes: [
      { domain: 'one.example.test', enabled: true, peerID: 'id1' },
      { domain: 'two.example.test', enabled: true, peerID: 'id2', basicAuth: true },
      { domain: 'three.example.test', enabled: false },
    ],
  };
  const geo = { enabled: true, persisted: true };
  const put = vi.fn(
    async (_url: string, _init: RequestInit) => new Response(null, { status: 204 }),
  );
  const fetcher = vi.fn(async (url: string, init: RequestInit) => {
    if (init.method === 'PUT') return put(url, init);
    if (url === '/api/setup/status') return Response.json(state);
    if (url === '/api/blocks') return Response.json({ ips: [], revision: 1 });
    if (url === '/api/status') return Response.json(services);
    if (url === '/api/geolocation') return Response.json(geo);
    throw new Error('Unexpected URL ' + url);
  });
  vi.stubGlobal('fetch', fetcher);
  return { state, services, geo, put, fetcher, user: userEvent.setup() };
}

describe('Gateway-wide changes', () => {
  it.each([true, false])(
    'reviews enabled domains before changing consent from %s',
    async (accepted) => {
      const { user, put } = fixture(accepted);
      render(<Settings />);
      await user.click(await screen.findByRole('checkbox', { name: /subscriber agreement/ }));
      const action = accepted ? 'Block public HTTPS' : 'Restore public HTTPS';
      await user.click(screen.getByRole('button', { name: 'Save settings' }));
      const dialog = within(await screen.findByRole('dialog', { name: action + '?' }));
      expect(dialog.getByText('one.example.test')).toBeTruthy();
      expect(dialog.getByText('two.example.test')).toBeTruthy();
      expect(dialog.queryByText('three.example.test')).toBeNull();
      expect(
        dialog.getByText(
          accepted ? /even with a valid certificate/ : /make all enabled services public/,
        ),
      ).toBeTruthy();
      await user.click(dialog.getByRole('button', { name: 'Cancel' }));
      expect(put).not.toHaveBeenCalled();
      await user.click(screen.getByRole('button', { name: 'Save settings' }));
      await user.click(await screen.findByRole('button', { name: action }));
      expect(put).toHaveBeenCalledTimes(1);
      expect(put.mock.calls[0][1].headers).toMatchObject({
        'If-Match': '3',
        'X-Confirm-Public-HTTPS-Revision': '7',
      });
      expect(JSON.parse(String(put.mock.calls[0][1].body)).acceptTerms).toBe(!accepted);
    },
  );

  it('requires a fresh review after concurrent route changes and confirms access separately', async () => {
    const { user, put, services } = fixture(false);
    put.mockResolvedValueOnce(new Response('Review services', { status: 409 }));
    render(<Settings />);
    fireEvent.change(await screen.findByLabelText('Tailscale administrators'), {
      target: { value: '' },
    });
    await user.click(screen.getByRole('checkbox', { name: /subscriber agreement/ }));
    await user.click(screen.getByRole('button', { name: 'Save settings' }));
    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getByText(/any untagged user/)).toBeTruthy();
    services.revision++;
    services.routes[2].enabled = true;
    await user.click(screen.getByRole('button', { name: 'Apply HTTPS and access changes' }));
    expect((await screen.findByRole('alert')).textContent).toBe('Review services');
    await user.click(screen.getByRole('button', { name: 'Review services again' }));
    expect(await screen.findByText('three.example.test')).toBeTruthy();
    expect(put).toHaveBeenCalledTimes(1);
    await user.click(screen.getByRole('button', { name: 'Apply HTTPS and access changes' }));
    expect(put.mock.calls[1][1].headers).toMatchObject({
      'X-Confirm-Admin-Change': '1',
      'X-Confirm-Public-HTTPS-Revision': '8',
    });
  });

  it('keeps access conflicts visible in the active dialog', async () => {
    const { user, put } = fixture();
    put.mockResolvedValueOnce(new Response('Settings changed', { status: 409 }));
    render(<Settings />);
    fireEvent.change(await screen.findByLabelText('Tailscale administrators'), {
      target: { value: '' },
    });
    await user.click(screen.getByRole('button', { name: 'Save settings' }));
    await user.click(await screen.findByRole('button', { name: 'Allow access and save' }));
    expect(within(screen.getByRole('dialog')).getByRole('alert').textContent).toBe(
      'Settings changed',
    );
  });

  it('reconciles a post-rename error, keeps the warning visible and retries with the new revision', async () => {
    const { state, user, put } = fixture();
    put.mockImplementationOnce(async () => {
      state.settingsRevision++;
      state.settings.admins.push('second@example.test');
      state.storageWarning = 'Storage uncertain after update';
      return new Response(state.storageWarning, {
        status: 500,
        headers: { 'X-TS-Egress-Applied': '1' },
      });
    });
    render(<Settings />);
    fireEvent.change(await screen.findByLabelText('Tailscale administrators'), {
      target: { value: 'admin@example.test,second@example.test' },
    });
    await user.click(screen.getByRole('button', { name: 'Save settings' }));
    expect((await screen.findByRole('alert')).textContent).toBe(state.storageWarning);
    expect(screen.queryByText('Settings saved.')).toBeNull();
    state.storageWarning = '';
    await user.click(screen.getByRole('button', { name: 'Retry settings save' }));
    expect(put.mock.calls[1][1].headers).toMatchObject({ 'If-Match': '4' });
    expect(await screen.findByText('Settings saved.')).toBeTruthy();
  });
});

describe('Country lookup storage', () => {
  it('shows an uncertain opt-out and retries the live preference', async () => {
    const { user, put, geo } = fixture();
    put.mockImplementationOnce(async () => {
      geo.enabled = false;
      geo.persisted = false;
      return new Response('Disk unavailable', { status: 500 });
    });
    render(<Settings />);
    await user.click(await screen.findByRole('checkbox', { name: /ipwho.is/ }));
    expect(await screen.findByText(/off now. This may change on restart/)).toBeTruthy();
    expect((screen.getByRole('checkbox', { name: /ipwho.is/ }) as HTMLInputElement).checked).toBe(
      false,
    );
    await user.click(screen.getByRole('button', { name: 'Retry saving preference' }));
    expect(put.mock.calls[1][1].body).toBe(JSON.stringify({ enabled: false }));
    expect(screen.queryByText(/off now. This may change on restart/)).toBeNull();
  });

  it('reports a failed read as unknown and offers retry', async () => {
    const { user, fetcher } = fixture();
    fetcher.mockRejectedValueOnce(new Error('Read failed'));
    render(<Settings />);
    expect(await screen.findByText(/preference unknown/)).toBeTruthy();
    expect(screen.queryByRole('checkbox', { name: /ipwho.is/ })).toBeNull();
    await user.click(screen.getByRole('button', { name: 'Retry lookup settings' }));
    expect(
      ((await screen.findByRole('checkbox', { name: /ipwho.is/ })) as HTMLInputElement).checked,
    ).toBe(true);
  });
});

// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { Settings } from './Settings';

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});
beforeEach(() => vi.stubGlobal('CSS', { escape: (v: string) => v }));
const response = (value: unknown, status = 200) =>
  new Response(status === 204 ? null : JSON.stringify(value), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
function setup(admins: string[] = ['admin@example.com']) {
  const fetcher = vi.fn(async (url: string, init?: RequestInit) => {
    if (init?.method === 'PUT') return response(null, 204);
    if (url === '/api/geolocation') return response({ enabled: false });
    if (url === '/api/blocks') return response({ ips: [], revision: 12 });
    if (url === '/api/blocks/preview') return response({ ip: '2001:db8:1:2::/64' });
    return response({
      settings: {
        hostname: 'gateway',
        admins,
        email: 'admin@example.com',
        acceptTerms: true,
        connect: true,
      },
      settingsRevision: 3,
      identity: 'admin@example.com',
      tailnet: { state: 'connected', peers: [] },
    });
  });
  vi.stubGlobal('fetch', fetcher);
  return fetcher;
}
describe('Settings drafts and administrator changes', () => {
  it('locks the settings draft during an immediate country-lookup preference save', async () => {
    const fetcher = setup();
    render(<Settings />);
    const admins = (await screen.findByLabelText('Tailscale administrators')) as HTMLInputElement;
    fireEvent.change(admins, { target: { value: 'admin@example.com,other@example.com' } });
    let finish!: (value: Response) => void;
    fetcher.mockImplementationOnce(
      () =>
        new Promise<Response>((resolve) => {
          finish = resolve;
        }),
    );
    await userEvent.setup().click(
      screen.getByRole('checkbox', {
        name: 'Send selected public client IPs to ipwho.is for country lookup',
      }),
    );
    expect(admins.disabled).toBe(true);
    fireEvent.submit(admins.closest('form')!);
    expect(fetcher.mock.calls.some(([url]) => url === '/api/setup/settings')).toBe(false);
    finish(response(null, 204));
    await waitFor(() => expect(admins.disabled).toBe(false));
  });
  it('reports that settings persisted when the follow-up status request fails', async () => {
    const fetcher = setup();
    render(<Settings />);
    const input = await screen.findByLabelText('Tailscale administrators');
    let persisted = false;
    fetcher.mockImplementation(async (url: string, init?: RequestInit) => {
      if (url === '/api/setup/settings' && init?.method === 'PUT') {
        persisted = true;
        return response(null, 204);
      }
      if (persisted) throw new Error('offline');
      return response({ ips: [] });
    });
    fireEvent.change(input, { target: { value: 'admin@example.com,other@example.com' } });
    await userEvent.setup().click(screen.getByRole('button', { name: 'Save settings' }));
    expect(
      await screen.findByText(/Settings were saved, but status could not be refreshed/),
    ).toBeTruthy();
  });
  it('disables save when unchanged and when normalized admins are unchanged', async () => {
    setup();
    render(<Settings />);
    const admins = await screen.findByLabelText('Tailscale administrators');
    const save = screen.getByRole('button', { name: 'Save settings' });
    expect((save as HTMLButtonElement).disabled).toBe(true);
    fireEvent.change(admins, { target: { value: ' admin@example.com, ' } });
    expect((save as HTMLButtonElement).disabled).toBe(true);
    fireEvent.change(admins, { target: { value: 'other@example.com' } });
    expect((save as HTMLButtonElement).disabled).toBe(false);
    fireEvent.change(admins, { target: { value: 'admin@example.com' } });
    expect((save as HTMLButtonElement).disabled).toBe(true);
  });
  it('cancel and confirm reload preserve/discard draft respectively', async () => {
    setup();
    render(<Settings />);
    const user = userEvent.setup();
    const input = await screen.findByLabelText('Tailscale administrators');
    fireEvent.change(input, { target: { value: 'draft@example.com' } });
    await user.click(screen.getByRole('button', { name: 'Reload settings' }));
    await user.click(screen.getByRole('button', { name: 'Cancel' }));
    expect((input as HTMLInputElement).value).toBe('draft@example.com');
    await user.click(screen.getByRole('button', { name: 'Reload settings' }));
    await user.click(screen.getByRole('button', { name: 'Confirm' }));
    await waitFor(() =>
      expect((screen.getByLabelText('Tailscale administrators') as HTMLInputElement).value).toBe(
        'admin@example.com',
      ),
    );
  });
  it('guards restricted-to-empty and sends only broadening confirmation', async () => {
    const fetcher = setup();
    render(<Settings />);
    const user = userEvent.setup();
    fireEvent.change(await screen.findByLabelText('Tailscale administrators'), {
      target: { value: '' },
    });
    await user.click(screen.getByRole('button', { name: 'Save settings' }));
    expect(
      await screen.findByRole('dialog', { name: 'Allow all untagged tailnet users?' }),
    ).toBeTruthy();
    await user.click(screen.getByRole('button', { name: 'Allow access and save' }));
    await waitFor(() =>
      expect(fetcher).toHaveBeenCalledWith(
        '/api/setup/settings',
        expect.objectContaining({
          headers: expect.objectContaining({ 'X-Confirm-Admin-Change': '1' }),
        }),
      ),
    );
    const headers = fetcher.mock.calls.find(([url]) => url === '/api/setup/settings')?.[1]
      ?.headers as Record<string, string>;
    expect(headers['X-Confirm-Admin-Lockout']).toBeUndefined();
  });
  it('warns before unload while dirty', async () => {
    setup();
    render(<Settings />);
    fireEvent.change(await screen.findByLabelText('Tailscale administrators'), {
      target: { value: 'other@example.com' },
    });
    const event = new Event('beforeunload', { cancelable: true });
    window.dispatchEvent(event);
    expect(event.defaultPrevented).toBe(true);
  });
  it('locks fields while a confirmed reload is pending', async () => {
    const fetcher = setup();
    render(<Settings />);
    const input = (await screen.findByLabelText('Tailscale administrators')) as HTMLInputElement;
    fireEvent.change(input, { target: { value: 'admin@example.com,draft@example.com' } });
    let finish!: (value: Response) => void;
    fetcher.mockImplementationOnce(
      () =>
        new Promise<Response>((resolve) => {
          finish = resolve;
        }),
    );
    const user = userEvent.setup();
    await user.click(screen.getByRole('button', { name: 'Reload settings' }));
    await user.click(screen.getByRole('button', { name: 'Confirm' }));
    expect(input.disabled).toBe(true);
    finish(
      response({
        settings: {
          hostname: 'gateway',
          admins: ['admin@example.com'],
          email: 'admin@example.com',
          acceptTerms: true,
          connect: true,
        },
        settingsRevision: 4,
        identity: 'admin@example.com',
        tailnet: { state: 'connected', peers: [] },
      }),
    );
    await waitFor(() => expect(input.disabled).toBe(false));
    expect(input.value).toBe('admin@example.com');
    expect(
      (screen.getByRole('button', { name: 'Save settings' }) as HTMLButtonElement).disabled,
    ).toBe(true);
  });
  it('locks the draft during a save and preserves it when the save fails', async () => {
    let finish!: (value: Response) => void;
    const fetcher = setup();
    fetcher.mockImplementation(async (url: string, init?: RequestInit) => {
      if (url === '/api/setup/settings' && init?.method === 'PUT')
        return new Promise<Response>((resolve) => {
          finish = resolve;
        });
      if (url === '/api/geolocation') return response({ enabled: false });
      if (url === '/api/blocks') return response({ ips: [] });
      if (url === '/api/setup/status')
        return response({
          settings: {
            hostname: 'gateway',
            admins: ['admin@example.com'],
            email: 'admin@example.com',
            acceptTerms: true,
            connect: true,
          },
          settingsRevision: 3,
          identity: 'admin@example.com',
          tailnet: { state: 'connected', peers: [] },
        });
      return response(null, 204);
    });
    render(<Settings />);
    const input = await screen.findByLabelText('Tailscale administrators');
    fireEvent.change(input, {
      target: { value: 'admin@example.com,draft@example.com' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Save settings' }));
    await waitFor(() => expect((input as HTMLInputElement).disabled).toBe(true));
    expect(
      (screen.getByRole('button', { name: 'Reload settings' }) as HTMLButtonElement).disabled,
    ).toBe(true);
    finish(response({ error: 'save failed' }, 500));
    await screen.findByText(/save failed/);
    expect((screen.getByLabelText('Tailscale administrators') as HTMLInputElement).value).toBe(
      'admin@example.com,draft@example.com',
    );
  });
  it('blocks an address range and sends the open access opt-in only for an empty list', async () => {
    const fetcher = setup();
    render(<Settings />);
    const user = userEvent.setup();
    const range = await screen.findByLabelText('IP address or range');
    await user.type(range, ' 2001:db8:1:2::42/64 ');
    await user.click(screen.getByRole('button', { name: 'Block' }));
    await screen.findByRole('alertdialog', { name: 'Block 2001:db8:1:2::/64?' });
    expect(fetcher.mock.calls.some(([, init]) => init?.method === 'PUT')).toBe(false);
    await user.click(screen.getByRole('button', { name: 'Block range' }));
    await waitFor(() =>
      expect(fetcher).toHaveBeenCalledWith(
        '/api/blocks',
        expect.objectContaining({
          method: 'PUT',
          headers: expect.objectContaining({ 'If-Match': '12' }),
          body: JSON.stringify({ ip: '2001:db8:1:2::/64', blocked: true }),
        }),
      ),
    );

    const admins = screen.getByLabelText('Tailscale administrators');
    const saved = () => {
      const calls = fetcher.mock.calls.filter(
        ([url, init]) => url === '/api/setup/settings' && init?.method === 'PUT',
      );
      return JSON.parse(String(calls[calls.length - 1]?.[1]?.body));
    };
    await waitFor(() => expect((admins as HTMLInputElement).disabled).toBe(false));
    fireEvent.change(admins, { target: { value: '' } });
    fireEvent.submit(admins.closest('form')!);
    await user.click(await screen.findByRole('button', { name: 'Allow access and save' }));
    await waitFor(() => expect(saved().openAccess).toBe(true));
  });
});

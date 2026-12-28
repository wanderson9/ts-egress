// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from 'vitest';
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { Setup } from './Setup';

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

const response = (value: unknown, status = 200) =>
  new Response(status === 204 ? null : JSON.stringify(value), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });

function setup() {
  const fetcher = vi.fn(async (url: string, init?: RequestInit) => {
    if (url === '/api/setup/session')
      return response({ claimed: true, authenticated: true, tailnet: false });
    if (url === '/api/setup/status')
      return response({
        settings: {
          hostname: 'ts-egress',
          admins: [],
          email: '',
          acceptTerms: false,
          connect: false,
        },
        settingsRevision: 1,
        tailnet: { state: 'not-connected', peers: [] },
      });
    if (url === '/api/setup/settings' && init?.method === 'PUT') return response(null, 204);
    return response({});
  });
  vi.stubGlobal('fetch', fetcher);
  vi.stubGlobal('CSS', { escape: (value: string) => value });
  return fetcher;
}

describe('first setup administrator access', () => {
  it('validates device names using the browser Unicode sets pattern syntax', async () => {
    setup();
    render(<Setup />);
    const field = (await screen.findByLabelText('Tailnet device name')) as HTMLInputElement;
    const name = new RegExp('^(?:' + field.pattern + ')$', 'v');
    for (const valid of ['a', 'ts-egress', '9'.repeat(63)]) expect(name.test(valid)).toBe(true);
    for (const invalid of ['-edge', 'edge-', 'A', 'a.b', 'a'.repeat(64)])
      expect(name.test(invalid)).toBe(false);
  });

  it('adopts the authorizing account by default and warns only on the explicit open access opt-in', async () => {
    const fetcher = setup();
    render(<Setup />);
    const user = userEvent.setup();
    const admins = await screen.findByLabelText('Tailscale administrators');

    expect(screen.getByText(/account that authorizes this gateway/)).toBeTruthy();
    expect(screen.getByRole('checkbox', { name: /Allow all untagged tailnet users/ })).toBeTruthy();
    expect(screen.queryByText(/full gateway administration/i)).toBeNull();

    fireEvent.change(screen.getByLabelText('Initial ACME registration email'), {
      target: { value: 'admin@example.com' },
    });
    await user.click(screen.getByRole('checkbox', { name: /I accept the Let's Encrypt/ }));
    await user.click(screen.getByRole('button', { name: /Save & continue/ }));
    await waitFor(() =>
      expect(fetcher).toHaveBeenCalledWith('/api/setup/settings', expect.anything()),
    );
    const saveCall = fetcher.mock.calls.find(([url]) => url === '/api/setup/settings');
    const body = JSON.parse(String(saveCall?.[1]?.body));
    expect(body.admins).toEqual([]);
    expect(body.openAccess).toBe(false);
  });
  it('sends explicit open access with a warning when opted in', async () => {
    const fetcher = setup();
    render(<Setup />);
    const user = userEvent.setup();
    await screen.findByLabelText('Tailscale administrators');
    await user.click(screen.getByRole('checkbox', { name: /Allow all untagged tailnet users/ }));
    expect(screen.getByRole('alert').textContent).toMatch(/full gateway administration/i);
    fireEvent.change(screen.getByLabelText('Initial ACME registration email'), {
      target: { value: 'admin@example.com' },
    });
    await user.click(screen.getByRole('checkbox', { name: /I accept the Let's Encrypt/ }));
    await user.click(screen.getByRole('button', { name: /Allow all untagged users and continue/ }));
    await waitFor(() =>
      expect(fetcher).toHaveBeenCalledWith('/api/setup/settings', expect.anything()),
    );
    const saveCall = fetcher.mock.calls.find(([url]) => url === '/api/setup/settings');
    expect(JSON.parse(String(saveCall?.[1]?.body)).openAccess).toBe(true);
    expect(saveCall?.[1]?.headers).toMatchObject({ 'X-Confirm-Admin-Change': '1' });
  });
});

const signedIn = { claimed: true, authenticated: true };
const sealed = {
  settings: {
    hostname: 'ts-egress',
    admins: [],
    connect: true,
    tailnetOnly: true,
    acceptTerms: true,
    email: '',
  },
  settingsRevision: 3,
  tailnet: {
    state: 'connected',
    magicDNS: true,
    https: true,
    peers: [],
    adminURL: 'https://gateway.test',
  },
};
const uncertain = () =>
  new Response('Applied, but storage is uncertain.', {
    status: 500,
    headers: { 'X-TS-Egress-Applied': '1' },
  });

function submitClaim(password = 'local test password') {
  fireEvent.change(screen.getByLabelText('Setup token'), { target: { value: 'test token' } });
  fireEvent.change(screen.getByLabelText('Administrator password'), {
    target: { value: password },
  });
  fireEvent.change(screen.getByLabelText('Confirm administrator password'), {
    target: { value: password },
  });
  fireEvent.submit(screen.getByLabelText('Setup token').closest('form')!);
}

describe('local recovery', () => {
  it('offers a retry instead of leaving a failed session or status read loading', async () => {
    const fetcher = setup();
    fetcher
      .mockRejectedValueOnce(new Error('Session offline'))
      .mockResolvedValueOnce(response(signedIn))
      .mockRejectedValueOnce(new Error('Status offline'));
    render(<Setup />);
    await screen.findByText(/Session offline/);
    expect(screen.queryByText(/Loading local console/)).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    await screen.findByText(/Status offline/);
    expect(screen.queryByText(/Loading gateway status/)).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    await screen.findByLabelText('Tailnet device name');
    expect(screen.queryByRole('alert')).toBeNull();
  });

  it('does not offer the consumed token after a successful claim and failed session refresh', async () => {
    const fetcher = setup();
    fetcher
      .mockResolvedValueOnce(response({ claimed: false, authenticated: false }))
      .mockResolvedValueOnce(response(null, 204))
      .mockRejectedValueOnce(new Error('Disconnected'));
    render(<Setup />);
    await screen.findByLabelText('Setup token');
    submitClaim();
    await screen.findByText(/Disconnected/);
    expect(screen.queryByLabelText('Setup token')).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    await screen.findByLabelText('Tailnet device name');
    expect(fetcher.mock.calls.filter(([url]) => url === '/api/setup/claim')).toHaveLength(1);
  });

  it.each([true, false])(
    'checks an ambiguous claim before resubmission, claimed=%s',
    async (claimed) => {
      const fetcher = setup();
      fetcher
        .mockResolvedValueOnce(response({ claimed: false, authenticated: false }))
        .mockRejectedValueOnce(new Error('Lost response'))
        .mockResolvedValueOnce(response({ claimed, authenticated: false }));
      render(<Setup />);
      await screen.findByLabelText('Setup token');
      submitClaim();
      await screen.findByText(claimed ? /This gateway is claimed/ : /Lost response/);
      expect(Boolean(screen.queryByLabelText('Setup token'))).toBe(!claimed);
      expect(fetcher.mock.calls.map(([url]) => url)).toEqual([
        '/api/setup/session',
        '/api/setup/claim',
        '/api/setup/session',
      ]);
    },
  );

  it('checks new password byte limits and accepts a recovered multibyte password on login', async () => {
    const fetcher = setup();
    fetcher
      .mockResolvedValueOnce(response({ claimed: false, authenticated: false }))
      .mockResolvedValueOnce(uncertain())
      .mockResolvedValueOnce(response({ claimed: true, authenticated: false }))
      .mockResolvedValueOnce(response(null, 204));
    render(<Setup />);
    await screen.findByLabelText('Setup token');
    submitClaim('é'.repeat(5));
    expect(screen.getByText('Password must be 12–72 UTF-8 bytes.')).toBeTruthy();
    submitClaim('é'.repeat(37));
    expect(fetcher).toHaveBeenCalledTimes(1);
    submitClaim('é'.repeat(6));
    await screen.findByText(/storage is uncertain.*Sign in/);
    const login = screen.getByLabelText('Administrator password') as HTMLInputElement;
    expect(login.hasAttribute('minlength')).toBe(false);
    fireEvent.change(login, { target: { value: 'é'.repeat(7) } });
    fireEvent.submit(login.closest('form')!);
    await screen.findByLabelText('Tailnet device name');
    expect(fetcher).toHaveBeenCalledWith(
      '/api/setup/login',
      expect.objectContaining({ body: JSON.stringify({ password: 'é'.repeat(7) }) }),
    );
  });

  it('keeps sign-out on the password page and clears a revoked session after a partial save', async () => {
    vi.stubGlobal('location', { ...window.location, pathname: '/password' });
    const fetcher = setup();
    fetcher.mockResolvedValueOnce(response(signedIn)).mockResolvedValueOnce(uncertain());
    render(<Setup />);
    const input = await screen.findByLabelText('New password');
    expect(screen.getByRole('button', { name: 'Sign out' })).toBeTruthy();
    fireEvent.change(screen.getByLabelText('Current password'), {
      target: { value: 'old test password' },
    });
    fireEvent.change(input, { target: { value: 'é'.repeat(37) } });
    fireEvent.submit(input.closest('form')!);
    expect(screen.getByText('Password must be 12–72 UTF-8 bytes.')).toBeTruthy();
    fireEvent.change(input, { target: { value: 'é'.repeat(36) } });
    fireEvent.submit(input.closest('form')!);
    await screen.findByText(/storage is uncertain.*new password/);
    expect(screen.queryByLabelText('New password')).toBeNull();
    expect(screen.getByLabelText('Administrator password')).toBeTruthy();
  });

  it('refreshes the applied settings revision and keeps a persistence warning after a partial save', async () => {
    const fetcher = setup();
    const ready = {
      ...sealed,
      settings: {
        ...sealed.settings,
        tailnetOnly: false,
        connect: false,
        email: 'me@example.test',
      },
    };
    fetcher
      .mockResolvedValueOnce(response(signedIn))
      .mockResolvedValueOnce(response(ready))
      .mockResolvedValueOnce(uncertain())
      .mockResolvedValueOnce(
        response({ ...ready, settingsRevision: 4, storageWarning: 'Check persistent storage.' }),
      );
    render(<Setup />);
    fireEvent.click(await screen.findByRole('button', { name: /Save & continue/ }));
    await screen.findByText('Check persistent storage.');
    fireEvent.click(screen.getByRole('button', { name: 'Connect to Tailscale →' }));
    await waitFor(() =>
      expect(fetcher).toHaveBeenCalledWith(
        '/api/setup/settings',
        expect.objectContaining({ headers: expect.objectContaining({ 'If-Match': '4' }) }),
      ),
    );
  });

  it('replaces private details with the sign-in form when the local session expires', async () => {
    vi.useFakeTimers();
    const fetcher = setup();
    fetcher
      .mockResolvedValueOnce(response(signedIn))
      .mockResolvedValueOnce(response(sealed))
      .mockResolvedValueOnce(new Response('sign in required', { status: 401 }));
    render(<Setup />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(screen.getByText('https://gateway.test/')).toBeTruthy();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(3000);
    });
    expect(screen.queryByText('https://gateway.test/')).toBeNull();
    expect(screen.getByLabelText('Administrator password')).toBeTruthy();
  });
});

describe('tailnet enrollment', () => {
  it('waits for approval, names only observed missing requirements and hides stale handoff links', async () => {
    vi.useFakeTimers();
    const fetcher = setup();
    fetcher
      .mockResolvedValueOnce(response(signedIn))
      .mockResolvedValueOnce(
        response({
          ...sealed,
          tailnet: {
            state: 'needs-approval',
            authURL: 'https://login.test',
            magicDNS: false,
            https: false,
          },
        }),
      )
      .mockResolvedValueOnce(response({ ...sealed, tailnet: { ...sealed.tailnet, https: false } }))
      .mockResolvedValueOnce(response(sealed))
      .mockRejectedValueOnce(new Error('Unavailable'));
    render(<Setup />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(screen.getByText('Waiting for device approval')).toBeTruthy();
    expect(screen.getByRole('link', { name: 'Tailscale device list' })).toBeTruthy();
    expect(screen.queryByText(/MagicDNS|Authorize on Tailscale|Open private dashboard/)).toBeNull();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(3000);
    });
    expect(screen.getByText(/Enable HTTPS in/)).toBeTruthy();
    expect(screen.queryByText(/MagicDNS|Open private dashboard/)).toBeNull();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(3000);
    });
    expect(screen.getByText('https://gateway.test/')).toBeTruthy();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(3000);
    });
    expect(screen.queryByText('https://gateway.test/')).toBeNull();
    expect(screen.getByRole('button', { name: 'Retry' })).toBeTruthy();
  });

  it('asks for local administrator setup on a tagged gateway before sealing', async () => {
    vi.useFakeTimers();
    const fetcher = setup();
    const initial = {
      ...sealed,
      settings: { ...sealed.settings, tailnetOnly: false, email: 'me@example.test' },
      tailnet: { state: 'connecting' },
    };
    fetcher
      .mockResolvedValueOnce(response(signedIn))
      .mockResolvedValueOnce(response(initial))
      .mockResolvedValueOnce(
        response({
          ...initial,
          settingsRevision: 4,
          tailnet: { ...sealed.tailnet, adminRecoveryRequired: true },
        }),
      );
    render(<Setup />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(3000);
    });
    expect(screen.getByText(/Go back and enter/)).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: '← Back' }));
    const save = screen.getByRole('button', { name: /Save & continue/ }) as HTMLButtonElement;
    expect(save.disabled).toBe(true);
    fireEvent.change(screen.getByLabelText('Tailscale administrators'), {
      target: { value: 'admin@example.test' },
    });
    expect(save.disabled).toBe(false);
    fireEvent.submit(save.closest('form')!);
    expect(fetcher).toHaveBeenCalledWith(
      '/api/setup/settings',
      expect.objectContaining({ headers: expect.objectContaining({ 'If-Match': '4' }) }),
    );
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
  });

  it('shows offline recovery for an already sealed gateway with no administrator', async () => {
    setup()
      .mockResolvedValueOnce(response(signedIn))
      .mockResolvedValueOnce(
        response({ ...sealed, tailnet: { ...sealed.tailnet, adminRecoveryRequired: true } }),
      );
    render(<Setup />);
    await screen.findByText(/offline recovery/);
    expect(screen.getByText(/-recover-admins/)).toBeTruthy();
    expect(screen.queryByText('Open private dashboard')).toBeNull();
    expect(screen.queryByLabelText('Tailscale administrators')).toBeNull();
  });

  it('starts reauthentication on the wrong network without retrying the existing connection', async () => {
    const fetcher = setup();
    const wrong = {
      ...sealed,
      tailnet: { state: 'wrong-tailnet', error: 'Sign in to the original tailnet.' },
    };
    fetcher
      .mockResolvedValueOnce(response(signedIn))
      .mockResolvedValueOnce(response(wrong))
      .mockResolvedValueOnce(response({ authURL: 'https://login.test/' }))
      .mockResolvedValueOnce(response(wrong));
    render(<Setup />);
    fireEvent.click(await screen.findByRole('button', { name: 'Sign in to original tailnet' }));
    await screen.findByRole('link', { name: /Authorize on Tailscale/ });
    expect(fetcher).toHaveBeenCalledWith('/api/setup/reauthenticate', expect.anything());
    expect(screen.queryByText('Retry connection')).toBeNull();
  });
});

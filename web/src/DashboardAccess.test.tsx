// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { AccessBoundary } from './AccessBoundary';
import { Dashboard } from './Dashboard';
import { Settings } from './Settings';

beforeEach(() => {
  vi.stubGlobal('CSS', { escape: (value: string) => value });
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

const routes = ['app.example.com', 'other.example.com'].map((domain) => ({
  domain,
  upstream: 'http://server:3000',
  enabled: true,
  peerID: 'device',
}));
const status = {
  revision: 1,
  routes,
  health: Object.fromEntries(
    routes.map(({ domain }) => [
      domain,
      {
        host: { state: 'Online' },
        backend: { state: 'Online', detail: '200 OK' },
        certificate: { state: 'Valid' },
      },
    ]),
  ),
};
const setup = {
  settings: {
    hostname: 'gateway',
    email: 'admin@example.com',
    admins: ['admin@example.com'],
    acceptTerms: true,
    connect: true,
  },
  settingsRevision: 1,
  identity: 'admin@example.com',
  tailnet: { state: 'connected', peers: [{ id: 'device', name: 'server', ips: [], online: true }] },
};
const denied = () =>
  new Response('not authorized', {
    status: 403,
    headers: { 'X-TS-Egress-Access': 'denied' },
  });

it('clears the route editor, password and service data when a poll loses access', async () => {
  const schedule = globalThis.setTimeout;
  let poll!: () => Promise<void>;
  vi.stubGlobal(
    'setTimeout',
    (callback: () => Promise<void>, delay: number, ...args: unknown[]) => {
      if (delay === 5000) {
        poll = callback;
        return 12345678;
      }
      return schedule(callback, delay, ...args);
    },
  );
  let revoked = false;
  const fetchMock = vi.fn(async (path: string) =>
    revoked ? denied() : Response.json(path === '/api/setup/status' ? setup : status),
  );
  vi.stubGlobal('fetch', fetchMock);
  const user = userEvent.setup();
  render(
    <AccessBoundary>
      <Dashboard />
    </AccessBoundary>,
  );
  await user.click(await screen.findByRole('button', { name: 'Edit app.example.com' }));
  await screen.findByRole('option', { name: 'server' });
  expect(screen.queryByText(/removes the Authorization header/)).toBeNull();
  await user.click(screen.getByRole('checkbox', { name: 'Require HTTP Basic authentication' }));
  expect(screen.getByText(/removes the Authorization header/)).toBeTruthy();
  fireEvent.change(screen.getByLabelText('Password'), { target: { value: 'discard this draft' } });
  revoked = true;
  await act(async () => {
    await poll();
  });
  expect(await screen.findByRole('heading', { name: 'Access denied' })).toBeTruthy();
  expect(screen.queryByRole('dialog')).toBeNull();
  expect(screen.queryByDisplayValue('discard this draft')).toBeNull();
  expect(document.body.textContent).not.toContain('app.example.com');
  expect(screen.queryByRole('button', { name: 'Save changes' })).toBeNull();
});

it('unmounts administrator drafts on denial from any settings endpoint', async () => {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (path: string, init?: RequestInit) => {
      if (init?.method === 'PUT') return denied();
      if (path === '/api/geolocation') return Response.json({ enabled: false, persisted: true });
      if (path === '/api/blocks') return Response.json({ ips: [], revision: 1 });
      return Response.json(setup);
    }),
  );
  render(
    <AccessBoundary>
      <Settings />
    </AccessBoundary>,
  );
  fireEvent.change(await screen.findByLabelText('Tailscale administrators'), {
    target: { value: 'admin@example.com,extra@example.com' },
  });
  await userEvent.setup().click(screen.getByRole('button', { name: 'Save settings' }));
  await screen.findByRole('heading', { name: 'Access denied' });
  expect(screen.queryByLabelText('Tailscale administrators')).toBeNull();
  expect(document.body.textContent).not.toContain('admin@example.com');
});

it('keeps the dashboard and marks stale observations for other HTTP failures', async () => {
  const fetchMock = vi.fn(async () => Response.json(status));
  vi.stubGlobal('fetch', fetchMock);
  render(
    <AccessBoundary>
      <Dashboard />
    </AccessBoundary>,
  );
  await screen.findByRole('button', { name: 'Edit app.example.com' });
  fetchMock.mockImplementationOnce(
    async () => new Response('invalid request origin', { status: 403 }),
  );
  await userEvent.setup().click(screen.getByRole('button', { name: 'Refresh' }));
  expect(await screen.findByText(/Displayed status may be outdated/)).toBeTruthy();
  expect(screen.getByRole('button', { name: 'Edit app.example.com' })).toBeTruthy();
});

it('leaves certificate validity separate from a global HTTPS block and unrelated edits', async () => {
  vi.stubGlobal(
    'fetch',
    vi.fn(async () => Response.json({ ...status, connection: { acceptTerms: false } })),
  );
  render(<Dashboard />);
  expect(await screen.findByText(/Public HTTPS is blocked for all services/)).toBeTruthy();
  const user = userEvent.setup();
  await user.click(screen.getByRole('checkbox', { name: 'Enable app.example.com' }));
  expect(screen.getByText(/Unsaved$/)).toBeTruthy();
  expect(
    screen.getByRole('button', { name: 'Certificate unknown for app.example.com' }),
  ).toBeTruthy();
  expect(screen.getByText(/HTTP 200/)).toBeTruthy();
  await user.click(screen.getByRole('button', { name: 'Certificate valid for other.example.com' }));
  expect(screen.getByText(/cached key pair/)).toBeTruthy();
});

it.each([true, false])(
  'clears a submitted draft after an applied storage error (readback %s)',
  async (canRead) => {
    let applied = false;
    const warning = 'Routes applied, but the change may not survive a restart.';
    const fetchMock = vi.fn(async (_: string, init?: RequestInit) => {
      if (init?.method === 'PUT') {
        applied = true;
        return new Response(warning, { status: 500, headers: { 'X-TS-Egress-Applied': '1' } });
      }
      if (applied && !canRead) throw new Error('offline');
      return Response.json(
        applied
          ? {
              ...status,
              revision: 2,
              routes: [{ ...routes[0], enabled: false }, routes[1]],
              storageWarning: warning,
            }
          : status,
      );
    });
    vi.stubGlobal('fetch', fetchMock);
    render(<Dashboard />);
    const user = userEvent.setup();
    await user.click(await screen.findByRole('checkbox', { name: 'Enable app.example.com' }));
    await user.click(screen.getByRole('button', { name: 'Save changes' }));
    await user.click(screen.getByRole('button', { name: 'Confirm' }));
    await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull());
    expect(await screen.findByText(warning)).toBeTruthy();
    expect(screen.queryByText('Changes saved.')).toBeNull();
    expect(screen.queryByText('Unsaved changes')).toBeNull();
    expect(screen.getByRole('button', { name: 'Save changes' })).toHaveProperty('disabled', true);
    expect(screen.getByRole('button', { name: 'Edit app.example.com' })).toHaveProperty(
      'disabled',
      !canRead,
    );
    expect(fetchMock.mock.calls.filter(([, init]) => init?.method === 'PUT')).toHaveLength(1);
    if (!canRead) {
      expect(screen.queryByRole('button', { name: 'Retry service save' })).toBeNull();
      return;
    }
    await user.click(screen.getByRole('button', { name: 'Retry service save' }));
    const retry = fetchMock.mock.calls.filter(([, init]) => init?.method === 'PUT').at(-1)?.[1];
    expect(retry?.headers).toMatchObject({ 'If-Match': '2' });
    expect(retry?.body).not.toContain('basicAuthPassword');
  },
);

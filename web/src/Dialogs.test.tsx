// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { Dashboard } from './Dashboard';
import { validPublicDomain } from './Dialogs';

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('validPublicDomain', () => {
  it('matches lowercase dotted DNS rules and actual IPv4 rejection', () => {
    expect(validPublicDomain('app.example.com')).toBe(true);
    expect(validPublicDomain('App.example.com')).toBe(false);
    expect(validPublicDomain('192.0.2.1')).toBe(false);
    expect(validPublicDomain('999.1.2.3')).toBe(true);
    expect(validPublicDomain('-bad.example.com')).toBe(false);
    expect(validPublicDomain(`${'a'.repeat(64)}.example.com`)).toBe(false);
  });
});

function status(certificates: Record<string, unknown> = {}) {
  return new Response(
    JSON.stringify({
      routes: ['app.example.com', 'other.example.com'].map((domain) => ({
        domain,
        upstream: 'http://host:3000',
        enabled: true,
      })),
      revision: 1,
      health: Object.fromEntries(
        Object.entries(certificates).map(([domain, certificate]) => [
          domain,
          { host: { state: 'Online' }, certificate },
        ]),
      ),
    }),
    { status: 200 },
  );
}

describe('Dashboard interactions', () => {
  it('opens renewal failure details and permits retry when validity remains Valid', async () => {
    const fetchMock = vi.fn(async (input: string) =>
      input === '/api/certificate/retry'
        ? new Response(null, { status: 202 })
        : status({
            'app.example.com': { state: 'Valid', attempt: 'Failed', detail: 'Renewal failed' },
          }),
    );
    vi.stubGlobal('fetch', fetchMock);
    render(<Dashboard />);
    await userEvent
      .setup()
      .click(await screen.findByRole('button', { name: 'Certificate failed for app.example.com' }));
    expect(screen.getByText('Valid')).toBeTruthy();
    expect(screen.getByText('Renewal failed')).toBeTruthy();
    await userEvent.setup().click(screen.getByRole('button', { name: 'Retry' }));
    expect(fetchMock).toHaveBeenCalledWith('/api/certificate/retry', expect.anything());
  });

  it('filters routes and leaves validation errors in the editor', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string) =>
        input === '/api/setup/status'
          ? new Response(
              JSON.stringify({ tailnet: { peers: [{ name: 'host', ips: [], online: true }] } }),
              { status: 200 },
            )
          : status(),
      ),
    );
    render(<Dashboard />);
    await screen.findByRole('button', { name: 'Certificate unknown for app.example.com' });
    fireEvent.change(screen.getByLabelText('Filter domains'), { target: { value: 'other' } });
    expect(
      screen.queryByRole('button', { name: 'Certificate unknown for app.example.com' }),
    ).toBeNull();
    await userEvent.setup().click(screen.getByRole('button', { name: 'Add service' }));
    fireEvent.change(await screen.findByLabelText('Domain'), {
      target: { value: '-bad.example.com' },
    });
    const dialog = screen.getByRole('dialog', { name: 'Add service' });
    fireEvent.change(await within(dialog).findByLabelText('Host'), {
      target: { value: 'host' },
    });
    await userEvent.setup().click(within(dialog).getByRole('button', { name: 'Add service' }));
    expect(await screen.findByRole('alert')).toBeTruthy();
  });
});

it('requires deliberate selection when a device name is recycled', async () => {
  const { ServiceEditor } = await import('./Dialogs');
  const onSave = vi.fn();
  vi.stubGlobal(
    'fetch',
    vi.fn(
      async () =>
        new Response(
          JSON.stringify({
            tailnet: {
              peers: [{ name: 'app.mine.ts.net', id: 'new-device', ips: [], online: true }],
            },
          }),
        ),
    ),
  );
  render(
    <ServiceEditor
      route={{
        domain: 'app.example.com',
        enabled: true,
        upstream: 'http://app.mine.ts.net:3000',
        peerID: 'old-device',
      }}
      onSave={onSave}
      onClose={() => {}}
    />,
  );
  expect((await screen.findByRole('alert')).textContent).toContain(
    'device at this address changed',
  );
  expect(screen.getByRole('alert').textContent).toContain(
    'Saved ID old-device · Current ID new-device',
  );
  const save = screen.getByRole('button', { name: 'Update service' }) as HTMLButtonElement;
  expect(save.disabled).toBe(true);
  const user = userEvent.setup();
  await user.selectOptions(screen.getByLabelText('Host'), 'app.mine.ts.net');
  await user.click(save);
  expect(onSave).toHaveBeenCalledWith(expect.objectContaining({ peerID: 'new-device' }));
});

it('keeps a pending password rotation on edit and drops both credentials on removal', async () => {
  const { ServiceEditor } = await import('./Dialogs');
  const onSave = vi.fn();
  vi.stubGlobal(
    'fetch',
    vi.fn(
      async () =>
        new Response(
          JSON.stringify({
            tailnet: { peers: [{ name: 'app.mine.ts.net', id: 'device', ips: [], online: true }] },
          }),
        ),
    ),
  );
  render(
    <ServiceEditor
      route={{
        domain: 'app.example.com',
        upstream: 'http://app.mine.ts.net:3000',
        peerID: 'device',
        enabled: true,
        basicAuth: true,
        basicAuthUser: 'reader',
        basicAuthPassword: 'pending password',
      }}
      onSave={onSave}
      onClose={() => {}}
    />,
  );
  const user = userEvent.setup();
  await screen.findByRole('option', { name: 'app.mine.ts.net' });
  const save = screen.getByRole('button', { name: 'Update service' });
  await user.click(save);
  expect(onSave).toHaveBeenLastCalledWith(
    expect.objectContaining({ basicAuthPassword: 'pending password' }),
  );
  await user.type(screen.getByLabelText('New password (leave blank to keep)'), 'another password');
  await user.click(screen.getByRole('checkbox', { name: 'Require HTTP Basic authentication' }));
  await user.click(save);
  expect(onSave).toHaveBeenLastCalledWith(
    expect.objectContaining({
      basicAuth: false,
      basicAuthUser: undefined,
      basicAuthPassword: undefined,
    }),
  );
});

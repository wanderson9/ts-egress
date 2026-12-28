// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ClientDetails } from './Activity';
import { BlockSettings } from './Blocks';

beforeEach(() => vi.stubGlobal('CSS', { escape: (v: string) => v }));
afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

const ip = '192.0.2.24';
const range = '192.0.2.0/24';
function activity(revision: number, state: 'clear' | 'blocked' | 'range') {
  return Response.json({
    activity: { clients: [{ ip, requests: 1, received: 1, sent: 2, errors: 0, lastSeen: 1 }] },
    countries: {},
    blockingAvailable: true,
    blocksRevision: revision,
    blockedIPs: state === 'blocked' ? [ip] : [],
    blockedRanges: state === 'range' ? { [ip]: range } : {},
  });
}
const advance = async (ms: number) => {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });
};

describe('Gateway-wide IP blocks', () => {
  it.each([
    ['clear', 'blocked', 'Block IP'],
    ['blocked', 'clear', 'Unblock IP'],
    ['clear', 'range', 'Block IP'],
  ] as const)(
    'dismisses the pending action when a poll changes %s to %s',
    async (from, to, label) => {
      vi.useFakeTimers();
      let changed = false;
      const fetcher = vi.fn(async (url: string, _options?: RequestInit) => {
        if (url === '/api/geolocation') return Response.json({ enabled: false });
        return changed ? activity(11, to) : activity(10, from);
      });
      vi.stubGlobal('fetch', fetcher);
      render(<ClientDetails domain="notes.example.test" />);
      await advance(0);
      fireEvent.click(screen.getByRole('button', { name: label }));
      expect(screen.getByRole('alertdialog')).toBeTruthy();
      changed = true;
      await advance(5100);
      expect(screen.queryByRole('alertdialog')).toBeNull();
      expect(screen.getByRole('alert').textContent).toMatch(/IP block status changed/);
      expect(fetcher.mock.calls.some(([, init]) => init?.method === 'PUT')).toBe(false);
      if (to === 'range') expect(screen.getByText('Blocked by ' + range)).toBeTruthy();
    },
  );

  it('discards an earlier poll resolving after a successful write', async () => {
    vi.useFakeTimers();
    let release!: (value: Response) => void;
    let polls = 0;
    const fetcher = vi.fn(async (url: string, init?: RequestInit) => {
      if (url === '/api/geolocation') return Response.json({ enabled: false });
      if (init?.method === 'PUT') return new Response(null, { status: 204 });
      polls++;
      if (polls === 2)
        return new Promise<Response>((resolve) => {
          release = resolve;
        });
      return polls === 1 ? activity(1, 'clear') : activity(2, 'blocked');
    });
    vi.stubGlobal('fetch', fetcher);
    render(<ClientDetails domain="notes.example.test" />);
    await advance(5100);
    fireEvent.click(screen.getByRole('button', { name: 'Block IP' }));
    await advance(1);
    fireEvent.click(screen.getByRole('button', { name: 'Block IP' }));
    await advance(1);
    expect(screen.getByRole('button', { name: 'Unblock IP' })).toBeTruthy();
    await act(async () => release(activity(1, 'clear')));
    expect(screen.getByRole('button', { name: 'Unblock IP' })).toBeTruthy();
    expect(polls).toBe(3);
  });

  it('displays a failed preference read as unknown and permits retry', async () => {
    let fail = true;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (url: string) => {
        if (url !== '/api/geolocation') return activity(1, 'clear');
        if (fail) throw new Error('offline');
        return Response.json({ enabled: false, persisted: false });
      }),
    );
    render(<ClientDetails domain="notes.example.test" />);
    await screen.findByText('Country lookup preference unavailable');
    expect(screen.queryByText('Country lookups disabled')).toBeNull();
    fail = false;
    await userEvent.setup().click(screen.getByRole('button', { name: 'Retry' }));
    expect(await screen.findByText('Country lookups disabled')).toBeTruthy();
    expect(screen.getByRole('alert').textContent).toMatch(/may change on restart/);
    expect(screen.queryByText('Enable in Settings')).toBeNull();
  });

  it('confirms the exact unblock and recovers an applied change with uncertain durability', async () => {
    const warning = 'IP block change applied, but the change may not survive a restart.';
    let revision = 4;
    const fetcher = vi.fn(async (url: string, init?: RequestInit) => {
      if (init?.method === 'PUT') {
        revision++;
        return new Response(warning, { status: 500, headers: { 'X-TS-Egress-Applied': '1' } });
      }
      if (url === '/api/blocks/retry') {
        revision++;
        return new Response(null, { status: 204 });
      }
      return Response.json({
        revision,
        ips: revision === 4 ? [range] : [],
        storageWarning: revision === 5 ? warning : '',
      });
    });
    vi.stubGlobal('fetch', fetcher);
    const user = userEvent.setup();
    render(<BlockSettings disabled={false} />);
    await user.click(await screen.findByRole('button', { name: 'Unblock ' + range }));
    expect(screen.getByRole('alertdialog', { name: 'Unblock ' + range + '?' })).toBeTruthy();
    expect(revision).toBe(4);
    await user.click(screen.getByRole('button', { name: 'Unblock range' }));
    await screen.findByText('No blocked IPs.');
    expect(fetcher).toHaveBeenCalledWith(
      '/api/blocks',
      expect.objectContaining({
        method: 'PUT',
        body: JSON.stringify({ ip: range, blocked: false }),
        headers: expect.objectContaining({ 'If-Match': '4' }),
      }),
    );
    expect(screen.getByRole('alert').textContent).toBe(warning);
    await user.click(screen.getByRole('button', { name: 'Retry save' }));
    await waitFor(() => expect(screen.queryByRole('alert')).toBeNull());
    expect(fetcher).toHaveBeenCalledWith(
      '/api/blocks/retry',
      expect.objectContaining({
        method: 'POST',
        headers: expect.objectContaining({ 'If-Match': '5' }),
      }),
    );
  });
});

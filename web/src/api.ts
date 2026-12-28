export type Route = {
  domain: string;
  upstream: string;
  peerID?: string;
  enabled: boolean;
  basicAuthUser?: string;
  basicAuthPassword?: string;
  basicAuth?: boolean;
};
export type Totals = {
  requests: number;
  received: number;
  sent: number;
  errors: number;
};
export type ServiceHealth = {
  host: { state: string; detail?: string };
  backend?: { state: string; detail?: string; checked?: string };
  certificate: { state: string; attempt?: string; detail?: string; expires?: string };
  lastError?: string;
  lastResponse?: string;
};
export type Client = Totals & { ip: string; lastSeen: number };
export type Activity = {
  activity: Totals & { clients: Client[]; limited: boolean };
  countries: Record<string, { country: string; flag: string }>;
  blockedIPs?: string[];
  blockedRanges?: Record<string, string>;
  blockingAvailable?: boolean;
  blocksRevision?: number;
  blockStorageWarning?: string;
};
export type Settings = {
  hostname: string;
  admins: string[];
  openAccess?: boolean;
  email: string;
  acceptTerms: boolean;
  connect: boolean;
  tailnetOnly?: boolean;
  geolocation?: boolean;
};
export type SetupStatus = {
  storageWarning?: string;
  identity?: string;
  settings: Settings;
  settingsRevision: number;
  geolocation: boolean;
  tailnet: {
    state: string;
    keyExpiry?: string;
    authURL?: string;
    adminURL?: string;
    adminRecoveryRequired?: boolean;
    error?: string;
    magicDNS: boolean;
    https: boolean;
    peers: { id?: string; name: string; ips: string[]; online: boolean }[];
  };
};
export class AppliedError extends Error {}
export class SessionExpiredError extends Error {}
export const accessDeniedEvent = 'ts-egress:access-denied';

export async function api<T>(
  path: string,
  method = 'GET',
  body?: unknown,
  headers: Record<string, string> = {},
): Promise<T> {
  const response = await fetch(path, {
    method,
    credentials: 'same-origin',
    redirect: 'error',
    // A stalled status poll must eventually mark observations as stale.
    signal: method === 'GET' ? AbortSignal.timeout(15_000) : undefined,
    headers:
      method === 'GET'
        ? headers
        : { 'Content-Type': 'application/json', 'X-TS-Egress': '1', ...headers },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  if (!response.ok) {
    if (response.status === 403 && response.headers.get('X-TS-Egress-Access') === 'denied') {
      window.dispatchEvent(new Event(accessDeniedEvent));
    }
    const message = (await response.text().catch(() => '')).trim();
    if (response.status === 401) throw new SessionExpiredError(message || 'Sign in again.');
    if (response.headers.get('X-TS-Egress-Applied') === '1') {
      throw new AppliedError(message || 'Changes applied. Storage could not be verified.');
    }
    throw new Error(message || `Request failed (${response.status})`);
  }
  return response.status === 204 || response.status === 202 ? (undefined as T) : response.json();
}
export function safeHTTPS(value?: string): string | undefined {
  try {
    const url = new URL(value || '');
    return url.protocol === 'https:' && !url.username && !url.password ? url.href : undefined;
  } catch {
    return undefined;
  }
}

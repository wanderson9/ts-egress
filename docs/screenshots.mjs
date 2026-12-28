// Capture the embedded React application. Every request is intercepted,
// including version checks. No gateway, user profile or live tailnet is used.
import { chromium } from 'playwright-core';
import { readFile } from 'node:fs/promises';
import { fileURLToPath } from 'node:url';
import assert from 'node:assert/strict';

const dist = new URL('../internal/ui/dist/', import.meta.url);
const output = (name) => fileURLToPath(new URL('images/' + name + '.png', import.meta.url));
const html = (await readFile(new URL('index.html', dist), 'utf8')).replace('__PAGE__', 'dashboard');
const version = (await readFile(new URL('../VERSION', import.meta.url), 'utf8')).trim();
const origin = 'https://gateway.example.test';
const routes = [
  { domain: 'notes.example.com', upstream: 'http://notes.example.ts.net:8080', enabled: true, peerID: 'demo-notes', basicAuth: true, basicAuthUser: 'reader' },
  { domain: 'photos.example.com', upstream: 'http://gallery.example.ts.net:2283', enabled: true, peerID: 'demo-gallery' },
  { domain: 'status.example.com', upstream: 'http://monitor.example.ts.net:3001', enabled: true, peerID: 'demo-monitor' },
  { domain: 'preview.example.com', upstream: 'http://build.example.ts.net:4321', enabled: false, peerID: 'demo-build' },
];
const peers = routes.map((route, i) => ({
  id: route.peerID, name: new URL(route.upstream).hostname,
  ips: ['100.64.0.' + (21 + i)], online: i !== 3,
}));
const clients = [
  { ip: '192.0.2.18', requests: 1480, received: 3460300, sent: 148219028, errors: 0, lastSeen: 1798377115 },
  { ip: '198.51.100.4', requests: 325, received: 842199, sent: 23883166, errors: 1, lastSeen: 1798376675 },
  { ip: '203.0.113.72', requests: 39, received: 55705, sent: 1278380, errors: 0, lastSeen: 1798374302 },
];
const notes = Object.fromEntries(['requests', 'received', 'sent', 'errors'].map(
  (key) => [key, clients.reduce((total, c) => total + c[key], 0)],
));
const sites = {
  'notes.example.com': notes,
  'photos.example.com': { requests: 4277, received: 44763281, sent: 2876391936, errors: 2 },
  'status.example.com': { requests: 963, received: 375112, sent: 2150040, errors: 0 },
};
const health = Object.fromEntries(routes.map(({ domain, enabled }, i) => [domain, {
  host: { state: enabled ? 'Online' : 'Offline' },
  backend: enabled ? { state: 'Online', detail: '200 OK', checked: '2026-12-27T13:12:00Z' } : undefined,
  certificate: enabled ? { state: 'Valid', expires: '2027-02-' + (14 + 4 * i) + 'T12:00:00Z' } : { state: 'Not issued' },
}]));

const browser = await chromium.launch({
  ...(process.env.CHROMIUM_PATH ? { executablePath: process.env.CHROMIUM_PATH } : { channel: 'chrome' }),
  chromiumSandbox: true,
});
try {
  const page = await browser.newPage({
    viewport: { width: 1120, height: 920 }, deviceScaleFactor: 2,
    timezoneId: 'UTC', locale: 'en-US', colorScheme: 'dark', reducedMotion: 'reduce',
    serviceWorkers: 'block',
  });
  const errors = [];
  page.setDefaultTimeout(9000);
  page.on('pageerror', (error) => errors.push(error.message));
  let adding = false;
  await page.route('**/*', async (request) => {
    const url = new URL(request.request().url());
    if (url.origin !== origin || request.request().method() !== 'GET') {
      errors.push('Unexpected request ' + url.pathname);
      return request.abort();
    }
    switch (url.pathname) {
      case '/dashboard': return request.fulfill({ contentType: 'text/html', body: html });
      case '/app.js':
      case '/app.css': return request.fulfill({ path: fileURLToPath(new URL(url.pathname.slice(1), dist)) });
      case '/api/status': {
        const examples = page.viewportSize().width < 600 ? [routes[0], routes[3]] : routes;
        return request.fulfill({ json: { routes: adding ? examples.slice(1) : examples, revision: 1, sites, health,
          connection: { configured: true, state: 'connected', needsLogin: false, acceptTerms: true } } });
      }
      case '/api/activity': return request.fulfill({ json: { activity: { ...notes, clients, limited: false }, countries: {}, blockingAvailable: true, blocksRevision: 1 } });
      case '/api/version': return request.fulfill({ json: { version: version + '+source', updateAvailable: false } });
      case '/api/geolocation': return request.fulfill({ json: { enabled: false, persisted: true } });
      case '/api/setup/status': return request.fulfill({ json: { tailnet: { state: 'connected', peers } } });
      default: errors.push(url.pathname); return request.abort();
    }
  });
  const capture = async (selector, name) => {
    const region = page.locator(selector);
    await page.mouse.move(1, 1);
    await region.evaluate((el) => el.ownerDocument.fonts.ready);
    const overflow = await region.evaluate((el) =>
      [el, ...el.querySelectorAll('.table-wrap')].some((n) => n.scrollWidth > n.clientWidth + 1 || n.scrollHeight > n.clientHeight + 1));
    assert.equal(overflow, false, name + ' has clipped content');
    await region.screenshot({ path: output(name), animations: 'disabled', caret: 'hide' });
  };
  await page.goto(origin + '/dashboard');
  await page.getByText('preview.example.com', { exact: false }).first().waitFor();
  await capture('main', 'services');
  await page.getByRole('button', { name: /notes\.example\.com/ }).first().click();
  await page.getByText(clients[0].ip, { exact: true }).waitFor();
  await capture('.client-details', 'clients');
  await page.setViewportSize({ width: 410, height: 1250 });
  await page.goto(origin + '/dashboard');
  await page.getByText('preview.example.com', { exact: false }).first().waitFor();
  await capture('main', 'services-mobile');
  await page.getByRole('button', { name: /notes\.example\.com/ }).first().click();
  await page.getByText(clients[0].ip, { exact: true }).waitFor();
  await capture('td[id="activity-notes.example.com"]', 'clients-mobile');
  await page.setViewportSize({ width: 1120, height: 920 });
  adding = true;
  await page.goto(origin + '/dashboard');
  await page.getByRole('button', { name: 'Add service' }).click();
  await page.getByLabel('Domain', { exact: true }).fill(routes[0].domain);
  await page.getByRole('combobox', { name: 'Host' }).selectOption(peers[0].name);
  await page.getByLabel('Port', { exact: true }).fill('8080');
  await page.getByText('Require HTTP Basic authentication').click();
  await page.getByLabel('Username', { exact: true }).fill('reader');
  await page.getByRole('heading', { name: 'Add service' }).click();
  await capture('.react-aria-Modal', 'add-service');
  assert.deepEqual(errors, []);
  console.log('Captured services, mobile services, client activity and the service editor.');
} finally {
  await browser.close();
}

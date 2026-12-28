import { Fragment, useEffect, useRef, useState } from 'react';
import { Button, Link } from 'react-aria-components';
import { api, AppliedError, type Route, type Totals, type ServiceHealth } from './api';
import { bytes, ClientDetails } from './Activity';
import { Check, Confirm, Notice, TableCell } from './components';
import { CertificateDialog, Reauthenticate, ServiceEditor } from './Dialogs';

type Status = {
  routes: Route[];
  revision: number;
  sites?: Record<string, Totals>;
  health?: Record<string, ServiceHealth>;
  connection?: { needsLogin?: boolean; acceptTerms?: boolean };
  storageWarning?: string;
};
function matchesSaved(old: Route | undefined, route: Route) {
  return (
    old &&
    old.upstream === route.upstream &&
    old.peerID === route.peerID &&
    old.enabled === route.enabled &&
    old.basicAuthUser === route.basicAuthUser &&
    !!old.basicAuth === !!route.basicAuth &&
    !route.basicAuthPassword
  );
}
// Summarize the same saved and draft routes used for the revision-checked write.
// Never include a draft password in the dialog.
function routeChanges(saved: Route[], draft: Route[]) {
  const previous = new Map(saved.map((route) => [route.domain, route]));
  const changes: { domain: string; summary: string; removeAuth: boolean; stopStreams: boolean }[] =
    [];
  for (const route of draft) {
    const old = previous.get(route.domain);
    previous.delete(route.domain);
    if (matchesSaved(old, route)) continue;
    const removeAuth = !!old?.basicAuth && !route.basicAuth;
    const access = !route.enabled
      ? 'Disabled'
      : !route.peerID
        ? 'Blocked until you select a device'
        : 'Public route';
    const auth = removeAuth
      ? 'Remove Basic authentication'
      : route.basicAuthPassword
        ? 'Set new Basic password'
        : route.basicAuth
          ? 'Basic authentication'
          : route.enabled && route.peerID
            ? 'No gateway authentication'
            : '';
    changes.push({
      domain: route.domain,
      summary: [
        access,
        route.upstream,
        old?.peerID && route.peerID && old.peerID !== route.peerID
          ? 'New device ' + route.peerID
          : '',
        auth,
      ]
        .filter(Boolean)
        .join(' · '),
      removeAuth,
      stopStreams: !!old?.enabled && !!old.peerID,
    });
  }
  for (const old of previous.values()) {
    changes.push({
      domain: old.domain,
      summary: 'Remove service',
      removeAuth: !!old.basicAuth,
      stopStreams: old.enabled && !!old.peerID,
    });
  }
  return changes;
}

export function Dashboard() {
  useEffect(() => {
    document.title = 'Services · ts-egress';
  }, []);
  const [routes, setRoutes] = useState<Route[]>([]),
    [sites, setSites] = useState<Record<string, Totals>>({}),
    [health, setHealth] = useState<Record<string, ServiceHealth>>({});
  const [savedRoutes, setSavedRoutes] = useState<Route[]>([]);
  const changes = routeChanges(savedRoutes, routes);
  const changedDomains = new Set(changes.map((change) => change.domain));
  const [observedRoutes, setObservedRoutes] = useState(new Map<string, Route>());
  const [httpsBlocked, setHttpsBlocked] = useState(false);
  const [storageWarning, setStorageWarning] = useState('');
  const [readbackError, setReadbackError] = useState('');
  const dirty = changes.length > 0;
  const [loaded, setLoaded] = useState(false),
    [message, setMessage] = useState(''),
    [statusError, setStatusError] = useState('');
  const [revision, setRevision] = useState(0);
  const [saving, setSaving] = useState(false);
  const [loading, setLoading] = useState(false);
  const locked = saving || loading || !!readbackError;
  const savingRef = useRef(false);
  const loadingRef = useRef(false);
  const requestEpoch = useRef(0);
  const [domainFilter, setDomainFilter] = useState('');
  const visibleRoutes = routes.filter((route) =>
    route.domain.includes(domainFilter.trim().toLowerCase()),
  );
  const [expanded, setExpanded] = useState<string[]>([]),
    [editor, setEditor] = useState<{ route?: Route }>(),
    [certificateDomain, setCertificateDomain] = useState<string>(),
    [needsLogin, setNeedsLogin] = useState(false);
  function accept(data: Status) {
    setSites(data.sites ?? {});
    setHealth(data.health ?? {});
    setObservedRoutes(new Map(data.routes.map((route) => [route.domain, route])));
    setNeedsLogin(data.connection?.needsLogin ?? false);
    setHttpsBlocked(data.connection?.acceptTerms === false);
    setStorageWarning(data.storageWarning ?? '');
    setStatusError('');
  }
  function replaceRoutes(data: Status) {
    setRevision(data.revision);
    setRoutes(data.routes);
    setSavedRoutes(data.routes);
    setLoaded(true);
    setReadbackError('');
  }
  async function refreshStatus() {
    const epoch = requestEpoch.current;
    const data = await api<Status>('/api/status');
    if (epoch === requestEpoch.current) accept(data);
  }
  async function load() {
    if (savingRef.current || loadingRef.current) return;
    loadingRef.current = true;
    setLoading(true);
    const epoch = ++requestEpoch.current;
    try {
      const data = await api<Status>('/api/status');
      if (epoch !== requestEpoch.current || savingRef.current) return;
      accept(data);
      replaceRoutes(data);
    } finally {
      loadingRef.current = false;
      setLoading(false);
    }
  }
  async function confirmLoad() {
    await load();
  }
  useEffect(() => {
    // Continue checking access while editing, but preserve the dialog's
    // starting revision even before the first field edit.
    let active = true,
      timer: ReturnType<typeof setTimeout>;
    async function poll() {
      const epoch = requestEpoch.current;
      try {
        const data = await api<Status>('/api/status');
        if (active && epoch === requestEpoch.current && !savingRef.current && !loadingRef.current) {
          accept(data);
          if (!dirty && !editor) replaceRoutes(data);
        }
      } catch (e) {
        if (active && epoch === requestEpoch.current) setStatusError((e as Error).message);
      }
      if (active) timer = setTimeout(poll, 5000);
    }
    if (savingRef.current) timer = setTimeout(poll, 5000);
    else void poll();
    return () => {
      active = false;
      clearTimeout(timer);
    };
  }, [dirty, editor]);
  useEffect(() => {
    const listener = (e: BeforeUnloadEvent) => {
      if (dirty || editor) {
        e.preventDefault();
        e.returnValue = '';
      }
    };
    window.addEventListener('beforeunload', listener);
    return () => window.removeEventListener('beforeunload', listener);
  }, [dirty, editor]);
  async function save(retry = false) {
    if (savingRef.current || loadingRef.current || readbackError) return;
    if (retry ? dirty || !storageWarning || statusError : !dirty) return;
    savingRef.current = true;
    requestEpoch.current++;
    setSaving(true);
    setMessage('');
    try {
      let warning = '';
      try {
        await api('/api/routes', 'PUT', routes, {
          'If-Match': String(revision),
          ...(changes.some((change) => change.removeAuth) ? { 'X-Confirm-Auth-Removal': '1' } : {}),
        });
      } catch (e) {
        if (!(e instanceof AppliedError)) throw e;
        warning = e.message;
        setStorageWarning(warning);
      }
      // The operation took effect. Drop secrets and never offer to resubmit it
      // even if the follow-up read fails or persistence is uncertain.
      const applied = routes.map(({ basicAuthPassword, ...route }) => route);
      setRoutes(applied);
      setSavedRoutes(applied);
      try {
        const data = await api<Status>('/api/status');
        accept(data);
        replaceRoutes(data);
        if (warning && !data.storageWarning) setStorageWarning(warning);
        if (!warning && !data.storageWarning) setMessage('Changes saved.');
      } catch (e) {
        const result = warning ? 'Changes applied' : 'Changes were saved';
        setReadbackError(
          `${result}, but status could not be refreshed. Reload before saving again. ${(e as Error).message}`,
        );
        setHealth({});
      }
    } finally {
      requestEpoch.current++;
      savingRef.current = false;
      setSaving(false);
    }
  }
  return (
    <>
      <header>
        <Link className="brand" href="/">
          ts-egress
        </Link>
        <Button className="secondary" onPress={() => window.location.assign('/settings')}>
          Settings
        </Button>
      </header>
      <div className="heading page-heading">
        <h1>Services</h1>
        <div className="actions">
          {dirty && <span>Unsaved changes</span>}
          {dirty ? (
            <Confirm
              label="Reload"
              title="Discard unsaved changes?"
              isDisabled={saving || loading}
              onConfirm={confirmLoad}
            >
              Your unsaved edits will be discarded.
            </Confirm>
          ) : (
            <Button
              className="secondary"
              isDisabled={saving || loading}
              onPress={() => {
                void load().catch((e) => setStatusError(e.message));
              }}
            >
              Refresh
            </Button>
          )}
          <Button isDisabled={!loaded || locked} onPress={() => setEditor({})}>
            Add service
          </Button>
          <Confirm
            label="Save changes"
            title="Apply service changes?"
            isDisabled={!dirty || locked}
            onConfirm={save}
          >
            {changes.map(({ domain, summary }) => (
              <span className="service-change" key={domain}>
                <strong>{domain}</strong>
                <br />
                {summary}
              </span>
            ))}
            {changes.some((change) => change.stopStreams) &&
              'Active streams on changed services will end.'}
          </Confirm>
        </div>
      </div>
      {httpsBlocked && (
        <p className="warning" role="alert">
          Public HTTPS is blocked for all services. Review the Let’s Encrypt agreement in{' '}
          <Link href="/settings">Settings</Link>.
        </p>
      )}
      {storageWarning && (
        <p className="error" role="alert">
          {storageWarning}{' '}
          {!dirty && !readbackError && (
            <Button
              className="secondary"
              isDisabled={locked || !!statusError}
              onPress={() => void save(true).catch((e) => setMessage(e.message))}
            >
              Retry service save
            </Button>
          )}
        </p>
      )}
      {readbackError && (
        <p className="error" role="alert">
          {readbackError}
        </p>
      )}
      {statusError && !readbackError && (
        <p className="error" role="alert">
          Status unavailable: {statusError}. Displayed status may be outdated.
        </p>
      )}
      <section className="panel">
        <div className="table-tools">
          <label className="native-field">
            Filter domains{' '}
            <input
              type="search"
              value={domainFilter}
              onChange={(e) => setDomainFilter(e.target.value)}
            />
          </label>
          <span>Last 24 hours of traffic · Resets on restart</span>
        </div>
        <div className="table-wrap">
          <table role="table" className="site-table data-table" aria-label="Service routes">
            <thead role="rowgroup">
              <tr role="row">
                {[
                  'Domain',
                  'Enabled',
                  'Host',
                  'Certificate',
                  'Requests',
                  'Received',
                  'Sent',
                  'Errors',
                  'Actions',
                ].map((label) => (
                  <th key={label} role="columnheader" scope="col">
                    {label}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody role="rowgroup">
              {visibleRoutes.map((route) => {
                const open = expanded.includes(route.domain),
                  total = sites[route.domain],
                  pending = changedDomains.has(route.domain),
                  observed = matchesSaved(observedRoutes.get(route.domain), route),
                  state = !pending && observed ? health[route.domain] : undefined,
                  cert = statusError ? undefined : state?.certificate;
                return (
                  <Fragment key={route.domain}>
                    <tr role="row" className="data-row">
                      <th role="rowheader" scope="row">
                        <Button
                          className="site-toggle"
                          aria-expanded={open}
                          aria-controls={`activity-${route.domain}`}
                          onPress={() =>
                            setExpanded((prev) =>
                              open
                                ? prev.filter((d) => d !== route.domain)
                                : [...prev, route.domain],
                            )
                          }
                        >
                          {open ? '▾' : '▸'} {route.domain}
                        </Button>
                        <small className="upstream">
                          <span
                            className={`backend-light ${!route.enabled ? 'disabled' : statusError || !state?.backend || ['Unknown', 'Stale'].includes(state.backend.state) ? 'unknown' : state.backend.state === 'Online' ? 'online' : 'offline'}`}
                            role="img"
                            aria-label={`Backend ${!route.enabled ? 'disabled' : statusError ? 'status unavailable' : (state?.backend?.state ?? 'unknown')}`}
                            title={
                              !route.enabled
                                ? 'Backend check disabled'
                                : statusError
                                  ? 'Backend status unavailable'
                                  : `${state?.backend?.state ?? 'Not checked'}${state?.backend?.detail ? ': ' + state.backend.detail : ''}${state?.backend?.checked && !state.backend.checked.startsWith('0001') ? ' — checked ' + new Date(state.backend.checked).toLocaleString() : ''}. HTTP origin check; separate from Tailscale host status.`
                            }
                          />{' '}
                          {route.upstream}
                          {route.enabled && !statusError && state?.backend && (
                            <span
                              className={
                                ['Error', 'Offline'].includes(state.backend.state) ? 'error' : ''
                              }
                            >
                              {' '}
                              ·{' '}
                              {state.backend.detail?.match(/^\d{3}\b/) &&
                              !['Stale', 'Unknown'].includes(state.backend.state)
                                ? 'HTTP ' + state.backend.detail.slice(0, 3)
                                : state.backend.state}
                            </span>
                          )}
                          {route.basicAuth && ' · Basic auth'}
                          {pending && <span className="warning"> · Unsaved</span>}
                          {!pending && !observed && !readbackError && (
                            <span className="warning"> · Changed elsewhere. Reload to review.</span>
                          )}
                          {!route.peerID && route.enabled && (
                            <span className="error"> · Blocked — select a device in Edit</span>
                          )}
                        </small>
                      </th>
                      <TableCell label="Enabled">
                        <Check
                          aria-label={`Enable ${route.domain}`}
                          isSelected={route.enabled}
                          isDisabled={locked}
                          onChange={(enabled) => {
                            if (enabled && !route.peerID) {
                              setEditor({ route: { ...route, enabled: true } });
                              return;
                            }
                            setRoutes((prev) =>
                              prev.map((r) => (r.domain === route.domain ? { ...r, enabled } : r)),
                            );
                            setMessage('');
                          }}
                        />
                      </TableCell>
                      <TableCell label="Host">
                        <span
                          title={state?.host.detail}
                          className={state?.host.state === 'Offline' ? 'error' : ''}
                        >
                          {statusError ? 'Unknown' : (state?.host.state ?? 'Unknown')}
                        </span>
                      </TableCell>
                      <TableCell label="Certificate">
                        {cert ? (
                          <Button
                            className={`status-button ${['Expired', 'Invalid', 'Failed', 'Error', 'Memory only', 'Unreadable', 'Not yet valid'].includes(cert.state) ? 'error' : ''}`}
                            aria-label={`Certificate ${cert.attempt === 'Failed' || cert.state === 'Failed' || cert.state === 'Error' ? 'failed' : cert.state.toLowerCase()} for ${route.domain}`}
                            onPress={() => setCertificateDomain(route.domain)}
                          >
                            {cert.attempt === 'Issuing'
                              ? 'Issuing'
                              : cert.attempt === 'Failed' ||
                                  cert.state === 'Error' ||
                                  cert.state === 'Failed'
                                ? 'Failed'
                                : cert.state}
                          </Button>
                        ) : (
                          <Button
                            className="status-button"
                            aria-label={`Certificate unknown for ${route.domain}`}
                            onPress={() => setCertificateDomain(route.domain)}
                          >
                            Unknown
                          </Button>
                        )}
                        {cert?.state === 'Not issued' && cert.detail === 'Waiting on traffic' && (
                          <small className="upstream">Waiting on traffic</small>
                        )}
                        {cert?.expires && !cert.expires.startsWith('0001') && (
                          <small className="upstream">
                            Expires {new Date(cert.expires).toLocaleDateString()}
                          </small>
                        )}
                      </TableCell>
                      <TableCell label="Requests">
                        {(total?.requests ?? 0).toLocaleString()}
                      </TableCell>
                      <TableCell label="Received">{bytes(total?.received)}</TableCell>
                      <TableCell label="Sent">{bytes(total?.sent)}</TableCell>
                      <TableCell label="Errors">{(total?.errors ?? 0).toLocaleString()}</TableCell>
                      <TableCell>
                        <div className="row-actions">
                          <Button
                            className="secondary"
                            aria-label={`Edit ${route.domain}`}
                            isDisabled={locked}
                            onPress={() => setEditor({ route })}
                          >
                            Edit
                          </Button>
                          <Button
                            className="secondary"
                            isDisabled={locked}
                            aria-label={`Remove ${route.domain}`}
                            onPress={() => {
                              setRoutes((prev) => prev.filter((r) => r.domain !== route.domain));
                              setMessage('');
                            }}
                          >
                            Remove
                          </Button>
                        </div>
                      </TableCell>
                    </tr>
                    <tr role="row" hidden={!open}>
                      <td role="cell" colSpan={9} id={`activity-${route.domain}`}>
                        {open && (
                          <>
                            {state?.backend?.detail && !statusError && (
                              <p>
                                Backend check · {state.backend.detail}
                                {state.backend.checked &&
                                  !state.backend.checked.startsWith('0001') &&
                                  ' · ' + new Date(state.backend.checked).toLocaleString()}
                              </p>
                            )}
                            {state?.lastError && (
                              <p className="error">
                                Last upstream error: {state.lastError}
                                {state.lastResponse &&
                                  ` (${new Date(state.lastResponse).toLocaleString()})`}
                              </p>
                            )}
                            <ClientDetails domain={route.domain} />
                          </>
                        )}
                      </td>
                    </tr>
                  </Fragment>
                );
              })}
            </tbody>
          </table>
          {loaded && routes.length > 0 && !visibleRoutes.length && (
            <p className="padded">No matching services.</p>
          )}
          {!routes.length && (
            <p className="padded">{loaded ? 'No services configured.' : 'Loading services…'}</p>
          )}
        </div>
      </section>
      <Notice message={message} />
      {editor && (
        <ServiceEditor
          route={editor.route}
          domainTaken={(domain) =>
            routes.some((r) => r.domain === domain && domain !== editor.route?.domain)
          }
          onClose={() => {
            if (!saving && !loading) setEditor(undefined);
          }}
          onSave={(route) => {
            if (savingRef.current || loading) return;
            setRoutes((prev) =>
              editor.route
                ? prev.map((r) => (r.domain === editor.route?.domain ? route : r))
                : [...prev, route],
            );
            setMessage('');
            setEditor(undefined);
          }}
        />
      )}
      {certificateDomain && (
        <CertificateDialog
          domain={certificateDomain}
          certificate={
            statusError ||
            changedDomains.has(certificateDomain) ||
            !routes.some(
              (r) =>
                r.domain === certificateDomain && matchesSaved(observedRoutes.get(r.domain), r),
            )
              ? undefined
              : health[certificateDomain]?.certificate
          }
          enabled={!httpsBlocked && routes.some((r) => r.domain === certificateDomain && r.enabled)}
          onClose={() => setCertificateDomain(undefined)}
          onRefresh={refreshStatus}
        />
      )}
      {needsLogin && <Reauthenticate />}
    </>
  );
}

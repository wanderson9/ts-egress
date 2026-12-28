import { useEffect, useRef, useState } from 'react';
import { Button, Form, Link } from 'react-aria-components';
import { api, AppliedError, type Route, type SetupStatus } from './api';
import { Check, Confirm, Field, Notice, Status } from './components';
import { LoggedOut, Popup } from './Dialogs';
import { BlockSettings } from './Blocks';

type Review = { https?: { revision: number; routes: Route[] } };
type CountryPreference = { enabled: boolean; persisted: boolean };

export function Settings() {
  useEffect(() => {
    document.title = 'Settings · ts-egress';
  }, []);
  const [data, setData] = useState<SetupStatus>();
  const [savedSettings, setSavedSettings] = useState<SetupStatus['settings']>();
  const [admins, setAdmins] = useState('');
  const [geo, setGeo] = useState<CountryPreference>();
  const [geoError, setGeoError] = useState('');
  const [connectionError, setConnectionError] = useState('');
  const [connectionChecked, setConnectionChecked] = useState<Date>();
  const [error, setError] = useState('');
  const [message, setMessage] = useState('');
  const [busy, setBusy] = useState(false);
  const busyRef = useRef(false);
  const settingsEpoch = useRef(0);
  const [loggedOut, setLoggedOut] = useState(false);
  const [review, setReview] = useState<Review>();
  const [accessLost, setAccessLost] = useState(false);
  const nextAdmins = admins
    .split(',')
    .map((v) => v.trim())
    .filter(Boolean);
  const removesAccess =
    !!data?.identity && nextAdmins.length > 0 && !nextAdmins.includes(data.identity);
  const savedAdmins = data?.settings.admins ?? [];
  const changesToOpenAccess = savedAdmins.length > 0 && nextAdmins.length === 0;
  const normalizedAdmins = (values: string[]) =>
    values
      .map((value) => value.trim())
      .filter(Boolean)
      .join(',');
  const changesHTTPS = data?.settings.acceptTerms !== savedSettings?.acceptTerms;
  const dirty =
    !!data &&
    !!savedSettings &&
    (normalizedAdmins(nextAdmins) !== normalizedAdmins(savedSettings.admins ?? []) ||
      data.settings.email !== savedSettings.email ||
      changesHTTPS);

  function acceptSettings(next: SetupStatus) {
    settingsEpoch.current++;
    setData(next);
    setSavedSettings(next.settings);
    setAdmins((next.settings.admins ?? []).join(','));
  }
  async function reloadSettings() {
    if (!data || busyRef.current) return;
    busyRef.current = true;
    setBusy(true);
    setError('');
    setMessage('');
    try {
      acceptSettings(await api<SetupStatus>('/api/setup/status'));
    } catch (e) {
      setError((e as Error).message);
    } finally {
      busyRef.current = false;
      setBusy(false);
    }
  }
  async function saveSettings(confirmed?: Review) {
    if (!data || busyRef.current) return;
    busyRef.current = true;
    setBusy(true);
    setError('');
    setMessage('');
    try {
      if (!confirmed && (changesHTTPS || removesAccess || changesToOpenAccess)) {
        if (changesHTTPS) {
          const { revision, routes } = await api<{ revision: number; routes: Route[] }>(
            '/api/status',
          );
          if (!Number.isSafeInteger(revision) || !Array.isArray(routes))
            throw new Error('Could not verify the current services. Try again.');
          setReview({ https: { revision, routes: routes.filter((route) => route.enabled) } });
        } else {
          setReview({});
        }
        return;
      }
      const settings = {
        ...data.settings,
        admins: nextAdmins,
        openAccess: nextAdmins.length === 0 && (changesToOpenAccess || !!data.settings.openAccess),
      };
      let warning = '';
      try {
        await api('/api/setup/settings', 'PUT', settings, {
          'If-Match': String(data.settingsRevision),
          ...(confirmed && changesToOpenAccess ? { 'X-Confirm-Admin-Change': '1' } : {}),
          ...(confirmed && removesAccess ? { 'X-Confirm-Admin-Lockout': '1' } : {}),
          ...(confirmed?.https
            ? { 'X-Confirm-Public-HTTPS-Revision': String(confirmed.https.revision) }
            : {}),
        });
      } catch (e) {
        if (!(e instanceof AppliedError)) throw e;
        warning = e.message;
      }
      setReview(undefined);
      acceptSettings({ ...data, settings, storageWarning: warning });
      if (removesAccess) {
        setAccessLost(true);
        setMessage(`${warning || 'Settings saved.'} Your administrator access was removed.`);
        return;
      }
      try {
        const next = await api<SetupStatus>('/api/setup/status');
        acceptSettings(next);
        if (!warning) setMessage('Settings saved.');
        else if (!next.storageWarning) setError(warning);
      } catch (e) {
        setError(
          `${warning ? 'Settings applied' : 'Settings were saved'}, but status could not be refreshed. Reload before saving again. ${(e as Error).message}`,
        );
      }
    } catch (e) {
      setError((e as Error).message);
    } finally {
      busyRef.current = false;
      setBusy(false);
    }
  }
  async function readGeo() {
    try {
      setGeo(await api<CountryPreference>('/api/geolocation'));
      setGeoError('');
    } catch (e) {
      setGeo(undefined);
      setGeoError((e as Error).message);
    }
  }
  useEffect(() => {
    void readGeo();
  }, []);
  async function saveGeo(enabled: boolean) {
    if (busyRef.current) return;
    busyRef.current = true;
    setBusy(true);
    setMessage('');
    setGeoError('');
    try {
      await api('/api/geolocation', 'PUT', { enabled });
      setGeo({ enabled, persisted: true });
      setMessage('Country lookup preference saved.');
    } catch (e) {
      // Opting out stops lookups immediately, even when the disk write fails.
      setGeo(undefined);
      await readGeo();
      setGeoError((reason) => [(e as Error).message, reason].filter(Boolean).join(' '));
    } finally {
      busyRef.current = false;
      setBusy(false);
    }
  }
  useEffect(() => {
    if (accessLost || loggedOut) return;
    let active = true;
    let timer: ReturnType<typeof setTimeout>;
    async function poll() {
      const epoch = settingsEpoch.current;
      try {
        const value = await api<SetupStatus>('/api/setup/status');
        if (active && epoch === settingsEpoch.current) {
          if (epoch === 0) {
            acceptSettings(value);
          } else {
            // Refresh observations without replacing an administrator's draft or revision.
            setData(
              (previous) =>
                previous && {
                  ...previous,
                  tailnet: value.tailnet,
                  storageWarning: value.storageWarning,
                },
            );
          }
          setConnectionError('');
          setConnectionChecked(new Date());
        }
      } catch (e) {
        if (active && epoch === settingsEpoch.current) setConnectionError((e as Error).message);
      }
      if (active) timer = setTimeout(poll, 5000);
    }
    void poll();
    return () => {
      active = false;
      clearTimeout(timer);
    };
  }, [accessLost, loggedOut]);
  useEffect(() => {
    const listener = (event: BeforeUnloadEvent) => {
      if (dirty) {
        event.preventDefault();
        event.returnValue = '';
      }
    };
    window.addEventListener('beforeunload', listener);
    return () => window.removeEventListener('beforeunload', listener);
  }, [dirty]);
  return (
    <>
      <header>
        <Link className="brand" href="/dashboard">
          ts-egress
        </Link>
        <Link href="/dashboard">Services</Link>
      </header>
      <div className="page-heading">
        <h1>Settings</h1>
      </div>
      <Notice message={review ? '' : error || message} />
      {accessLost ? (
        <p>
          Use an allowed Tailscale identity to manage this gateway. If no allowed administrator can
          connect, use the host's administrator recovery command.
        </p>
      ) : !data ? (
        connectionError ? (
          <p role="alert">Settings unavailable: {connectionError}</p>
        ) : (
          <p role="status">Loading settings…</p>
        )
      ) : (
        <>
          <section className="panel padded">
            <h2>Gateway</h2>
            {data.storageWarning && (
              <p className="error" role="alert">
                {data.storageWarning}
              </p>
            )}
            <Form
              onSubmit={(event) => {
                event.preventDefault();
                void saveSettings();
              }}
            >
              <Field label="Tailnet device name" value={data.settings.hostname} isDisabled />
              <Field
                label="Tailscale administrators"
                description="Comma-separated login names. Leaving this empty allows every untagged user on your tailnet, after you confirm."
                value={admins}
                isDisabled={busy}
                onChange={setAdmins}
              />
              <Field
                label="Initial ACME registration email"
                description="Used only for initial registration. Existing account contacts must be updated with the certificate authority."
                type="email"
                isRequired
                isDisabled={busy || data.settings.connect}
                value={data.settings.email}
                onChange={(email) => setData({ ...data, settings: { ...data.settings, email } })}
              />
              <Check
                isSelected={data.settings.acceptTerms}
                isDisabled={busy}
                onChange={(acceptTerms) =>
                  setData({ ...data, settings: { ...data.settings, acceptTerms } })
                }
              >
                I accept the Let's Encrypt subscriber agreement.
              </Check>
              <Link href="https://letsencrypt.org/repository/" target="_blank" rel="noreferrer">
                Read the subscriber agreement
              </Link>
              <div className="actions">
                {dirty ? (
                  <Confirm
                    label="Reload settings"
                    title="Discard unsaved changes?"
                    isDisabled={busy}
                    onConfirm={reloadSettings}
                  >
                    Your unsaved edits will be discarded.
                  </Confirm>
                ) : (
                  <Button className="secondary" isDisabled={busy || dirty} onPress={reloadSettings}>
                    Reload settings
                  </Button>
                )}
                <Button type="submit" isDisabled={busy || (!dirty && !data.storageWarning)}>
                  {!dirty && data.storageWarning ? 'Retry settings save' : 'Save settings'}
                </Button>
              </div>
            </Form>
          </section>
          <section className="panel padded">
            <h2>Country lookups</h2>
            {geo ? (
              <Check isSelected={geo.enabled} isDisabled={busy} onChange={saveGeo}>
                Send selected public client IPs to ipwho.is for country lookup
              </Check>
            ) : geoError ? (
              <p role="alert">Country lookup preference unknown.</p>
            ) : (
              <p role="status">Checking country lookup preference…</p>
            )}
            {geoError && (
              <p className="error" role="alert">
                {geoError}
              </p>
            )}
            {geo?.persisted === false && (
              <>
                <p className="error" role="alert">
                  Country lookups are {geo.enabled ? 'on' : 'off'} now. This may change on restart.
                </p>
                <Button
                  className="secondary"
                  isDisabled={busy}
                  onPress={() => saveGeo(geo.enabled)}
                >
                  Retry saving preference
                </Button>
              </>
            )}
            {!geo && geoError && (
              <Button
                className="secondary"
                isDisabled={busy}
                onPress={() => {
                  setGeoError('');
                  void readGeo();
                }}
              >
                Retry lookup settings
              </Button>
            )}
          </section>
          {!loggedOut && <BlockSettings disabled={busy} />}
          <section className="panel padded">
            <h2>Tailscale</h2>
            <Status
              tone={connectionError ? 'warn' : data.tailnet.state === 'connected' ? 'ok' : 'warn'}
            >
              {connectionError
                ? 'Connection status unavailable'
                : data.tailnet.state === 'connected'
                  ? 'Connected'
                  : 'Connection needs attention'}
            </Status>
            {connectionError && (
              <p role="alert">{connectionError}. Previous status may be outdated.</p>
            )}
            {!connectionError && data.tailnet.keyExpiry && (
              <p>Gateway key expires {new Date(data.tailnet.keyExpiry).toLocaleString()}</p>
            )}
            {connectionChecked && <p>Last checked {connectionChecked.toLocaleTimeString()}</p>}
            {data.tailnet.error && <Notice message={data.tailnet.error} />}
            <div className="actions">
              <Confirm
                destructive
                label="Log out of Tailscale"
                title="Log out of Tailscale?"
                isDisabled={busy}
                onConfirm={async () => {
                  await api('/api/setup/tailscale/logout', 'POST', {});
                  setLoggedOut(true);
                }}
              >
                The private dashboard and public services will become unavailable until you sign
                back in from the gateway's local console.
              </Confirm>
            </div>
          </section>
        </>
      )}
      {loggedOut && <LoggedOut />}
      {review && data && (
        <Popup
          title={
            review.https
              ? data.settings.acceptTerms
                ? 'Restore public HTTPS?'
                : 'Block public HTTPS?'
              : removesAccess
                ? 'Remove your administrator access?'
                : 'Allow all untagged tailnet users?'
          }
          onClose={() => {
            if (!busy) setReview(undefined);
          }}
          blocking={busy}
        >
          {review.https && (
            <>
              <p>
                {data.settings.acceptTerms
                  ? "Accepting the Let's Encrypt agreement may make all enabled services public again."
                  : 'Withdrawing consent blocks new HTTPS requests to every service, even with a valid certificate. Existing streams may continue.'}
              </p>
              {review.https.routes.length ? (
                <ul aria-label="Enabled services">
                  {review.https.routes.map((route) => (
                    <li key={route.domain}>
                      <strong>{route.domain}</strong>
                      {!route.peerID
                        ? ' · No device selected'
                        : route.basicAuth
                          ? ' · Basic authentication'
                          : ' · No gateway authentication'}
                    </li>
                  ))}
                </ul>
              ) : (
                <p>No services are enabled.</p>
              )}
            </>
          )}
          {removesAccess && (
            <p>
              You will lose dashboard access immediately. Another allowed administrator must restore
              it, or you must run administrator recovery on the host.
            </p>
          )}
          {changesToOpenAccess && (
            <p>
              An empty administrator list allows any untagged user on your tailnet to access the
              dashboard.
            </p>
          )}
          {error && (
            <p className="error" role="alert">
              {error}
            </p>
          )}
          <div className="actions">
            <Button className="secondary" isDisabled={busy} onPress={() => setReview(undefined)}>
              Cancel
            </Button>
            {review.https && error ? (
              <Button isDisabled={busy} onPress={() => saveSettings()}>
                Review services again
              </Button>
            ) : (
              <Button className="danger" isDisabled={busy} onPress={() => saveSettings(review)}>
                {review.https
                  ? removesAccess || changesToOpenAccess
                    ? 'Apply HTTPS and access changes'
                    : data.settings.acceptTerms
                      ? 'Restore public HTTPS'
                      : 'Block public HTTPS'
                  : removesAccess
                    ? 'Save and remove my access'
                    : 'Allow access and save'}
              </Button>
            )}
          </div>
        </Popup>
      )}
    </>
  );
}

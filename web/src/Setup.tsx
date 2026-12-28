import { useCallback, useEffect, useRef, useState } from 'react';
import { Button, Form, Link } from 'react-aria-components';
import {
  api,
  AppliedError,
  safeHTTPS,
  SessionExpiredError,
  type Settings,
  type SetupStatus,
} from './api';
import { Check, Field, Notice, Status } from './components';

type Session = { claimed: boolean; authenticated: boolean; tailnet?: boolean };
type SignedOut = (message: string) => void;

function passwordIssue(password: string) {
  const bytes = new TextEncoder().encode(password).length;
  return bytes < 12 || bytes > 72 ? 'Password must be 12–72 UTF-8 bytes.' : '';
}

function Retry({ error, onRetry }: { error: string; onRetry: () => void }) {
  return (
    <div className="actions">
      <p role="alert" className="error">
        {error}
      </p>
      <Button className="secondary" onPress={onRetry}>
        Retry
      </Button>
    </div>
  );
}

export function Setup() {
  const [session, setSession] = useState<Session>();
  const [readError, setReadError] = useState('');
  const [message, setMessage] = useState('');
  const [busy, setBusy] = useState(false);
  const [check, setCheck] = useState<{ failure?: Error; claiming?: boolean }>({});
  const passwordPage = location.pathname === '/password';
  const title = !session
    ? 'Gateway setup'
    : !session.authenticated
      ? session.claimed
        ? 'Sign in'
        : 'Create administrator'
      : passwordPage
        ? 'Change password'
        : 'Gateway setup';
  useEffect(() => {
    document.title = title + ' · ts-egress';
  }, [title]);

  // A lost response can follow a successful claim. Always read the session
  // before offering the single-use setup token form again.
  useEffect(() => {
    let active = true;
    setReadError('');
    api<Session>('/api/setup/session')
      .then((current) => {
        if (!active) return;
        setSession(current);
        if (check.failure instanceof AppliedError) {
          setMessage(
            check.failure.message +
              (current.authenticated ? '' : ' Sign in with the password you chose.'),
          );
        } else if (check.claiming && current.claimed && !current.authenticated) {
          setMessage('This gateway is claimed. Sign in with your administrator password.');
        } else {
          setMessage(current.authenticated ? '' : (check.failure?.message ?? ''));
        }
      })
      .catch((error) => {
        if (active) setReadError('Could not check the local session. ' + error.message);
      });
    return () => {
      active = false;
    };
  }, [check]);

  const signedOut = useCallback((reason: string) => {
    setSession({ claimed: true, authenticated: false });
    setMessage(reason);
  }, []);

  async function signOut() {
    setBusy(true);
    try {
      await api('/api/setup/logout', 'POST', {});
      signedOut('Signed out.');
    } catch (e) {
      if (e instanceof SessionExpiredError) signedOut('Signed out.');
      else setMessage('Could not confirm sign-out. ' + (e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  async function authenticate(form: HTMLFormElement, claimed: boolean) {
    if (busy) return;
    const values = new FormData(form);
    const password = String(values.get('password'));
    if (!claimed) {
      const issue = passwordIssue(password);
      if (issue || password !== values.get('confirmation')) {
        setMessage(issue || 'Passwords do not match.');
        return;
      }
    }
    setBusy(true);
    setMessage('');
    let failure: Error | undefined;
    try {
      await api(
        claimed ? '/api/setup/login' : '/api/setup/claim',
        'POST',
        claimed ? { password } : { password, setupToken: String(values.get('token')).trim() },
      );
    } catch (error) {
      failure = error as Error;
    } finally {
      setSession(undefined);
      setCheck({ failure, claiming: !claimed });
      setBusy(false);
    }
  }

  return (
    <>
      <header>
        <Link className="brand" href={session?.tailnet ? '/dashboard' : '/'}>
          ts-egress
        </Link>
        {session?.authenticated && !session.tailnet && (
          <Button className="secondary" isDisabled={busy} onPress={signOut}>
            Sign out
          </Button>
        )}
      </header>
      <div className="page-heading">
        <h1>{title}</h1>
      </div>
      <Notice message={message} />
      {!session ? (
        readError ? (
          <Retry error={readError} onRetry={() => setCheck({ ...check })} />
        ) : (
          <p role="status">Loading local console…</p>
        )
      ) : session.tailnet ? (
        <Link href="/dashboard">Open private dashboard</Link>
      ) : !session.authenticated ? (
        <section className="panel padded">
          <Form
            onSubmit={(e) => {
              e.preventDefault();
              void authenticate(e.currentTarget, session.claimed);
            }}
          >
            {!session.claimed && (
              <Field
                label="Setup token"
                name="token"
                type="password"
                description="Read setup-token in the state directory. For Docker, run docker compose exec ts-egress cat /data/setup-token"
                autoComplete="off"
                isRequired
              />
            )}
            <Field
              label="Administrator password"
              name="password"
              type="password"
              description={session.claimed ? undefined : '12–72 UTF-8 bytes'}
              autoComplete={session.claimed ? 'current-password' : 'new-password'}
              isRequired
            />
            {!session.claimed && (
              <Field
                label="Confirm administrator password"
                name="confirmation"
                type="password"
                autoComplete="new-password"
                isRequired
              />
            )}
            <div className="actions">
              <Button type="submit" isDisabled={busy}>
                {busy ? 'Saving…' : session.claimed ? 'Sign in →' : 'Create administrator →'}
              </Button>
            </div>
          </Form>
        </section>
      ) : passwordPage ? (
        <LocalPassword signedOut={signedOut} />
      ) : (
        <LocalConsole signedOut={signedOut} />
      )}
    </>
  );
}

type Draft = { settings: Settings; revision: number };

function newDraft(data: SetupStatus): Draft {
  return {
    settings: { ...data.settings, admins: data.settings.admins ?? [] },
    revision: data.settingsRevision,
  };
}

function LocalConsole({ signedOut }: { signedOut: SignedOut }) {
  const [status, setStatus] = useState<SetupStatus>();
  const [draft, setDraft] = useState<Draft>();
  const [step, setStep] = useState<1 | 2>();
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState('');
  const [readError, setReadError] = useState('');
  const [retry, setRetry] = useState(0);
  const [waitingForLogin, setWaitingForLogin] = useState(false);
  const [requestedLoginURL, setRequestedLoginURL] = useState<string>();
  const heading = useRef<HTMLHeadingElement>(null);

  useEffect(() => {
    if (busy) return;
    let active = true;
    let timer: ReturnType<typeof setTimeout>;
    async function poll() {
      try {
        const data = await api<SetupStatus>('/api/setup/status');
        if (!active) return;
        setStatus(data);
        setReadError('');
        setStep((previous) =>
          data.settings.tailnetOnly ? 2 : (previous ?? (data.settings.connect ? 2 : 1)),
        );
        if (data.settings.tailnetOnly) {
          setDraft(undefined);
        } else {
          // Polls must never advance an unsaved draft's If-Match revision.
          setDraft((previous) => previous ?? newDraft(data));
        }
        if (!data.settings.connect) return;
      } catch (error) {
        if (!active) return;
        if (error instanceof SessionExpiredError) {
          signedOut('Session expired. Sign in again.');
          return;
        }
        setReadError('Could not check gateway status. ' + (error as Error).message);
        setRequestedLoginURL(undefined);
      }
      timer = setTimeout(poll, 3000);
    }
    void poll();
    return () => {
      active = false;
      clearTimeout(timer);
    };
  }, [busy, retry, signedOut]);

  const statusLoaded = !!status;
  useEffect(() => {
    heading.current?.focus();
  }, [step, statusLoaded]);

  function failed(error: unknown) {
    if (error instanceof SessionExpiredError) signedOut('Session expired. Sign in again.');
    else setMessage((error as Error).message);
  }

  async function save(connect: boolean) {
    if (!draft || busy || readError || status?.settingsRevision !== draft.revision) return;
    const admins = draft.settings.admins.map((a) => a.trim()).filter(Boolean);
    const settings = {
      ...draft.settings,
      admins,
      openAccess: admins.length === 0 && !!draft.settings.openAccess,
      connect,
    };
    if (!settings.email || !settings.acceptTerms) {
      setMessage('Add a certificate contact email and accept the certificate terms to continue.');
      return;
    }
    setBusy(true);
    setMessage('');
    try {
      await api('/api/setup/settings', 'PUT', settings, {
        'If-Match': String(draft.revision),
        ...(settings.openAccess ? { 'X-Confirm-Admin-Change': '1' } : {}),
      });
    } catch (error) {
      failed(error);
      if (!(error instanceof AppliedError)) return;
    } finally {
      setBusy(false);
    }
    // Wait for the next authoritative revision even when directory sync failed.
    setStatus(undefined);
    setDraft(undefined);
    setStep(2);
    setRetry((n) => n + 1);
  }

  const tailnet = readError ? undefined : status?.tailnet;
  const state = tailnet?.state;
  const needsLogin = state === 'needs-login' || state === 'wrong-tailnet';
  const loginURL =
    state === 'needs-approval'
      ? undefined
      : (safeHTTPS(tailnet?.authURL) ?? (needsLogin ? requestedLoginURL : undefined));
  const adminURL =
    state === 'connected' &&
    tailnet?.magicDNS &&
    tailnet.https &&
    !tailnet.authURL &&
    !tailnet.adminRecoveryRequired &&
    status?.settings.tailnetOnly
      ? safeHTTPS(tailnet.adminURL)
      : undefined;
  const sealed = !!status?.settings.tailnetOnly;
  const revisionChanged = !!draft && status?.settingsRevision !== draft.revision;

  useEffect(() => {
    if (!needsLogin || tailnet?.authURL) setRequestedLoginURL(undefined);
    if (loginURL || !needsLogin) setWaitingForLogin(false);
  }, [loginURL, needsLogin, tailnet?.authURL]);

  useEffect(() => {
    if (!waitingForLogin) return;
    const timer = setTimeout(() => {
      setWaitingForLogin(false);
      setMessage('The sign-in link is taking longer than expected. You can try again.');
    }, 30000);
    return () => clearTimeout(timer);
  }, [waitingForLogin]);

  async function connect(reauthenticate: boolean) {
    if (waitingForLogin || busy) return;
    setMessage('');
    setBusy(true);
    try {
      if (reauthenticate) {
        setWaitingForLogin(true);
        const result = await api<{ authURL?: string }>('/api/setup/reauthenticate', 'POST', {});
        setRequestedLoginURL(safeHTTPS(result.authURL));
      } else {
        await api('/api/setup/connect', 'POST', {});
      }
    } catch (error) {
      setWaitingForLogin(false);
      failed(error);
    } finally {
      setBusy(false);
      setRetry((n) => n + 1);
    }
  }

  const settings = draft?.settings;
  const update = (changes: Partial<Settings>) => {
    if (draft) setDraft({ ...draft, settings: { ...draft.settings, ...changes } });
  };
  const needsAdmin = !!tailnet?.adminRecoveryRequired;
  const noAdmins = settings?.admins.every((admin) => !admin.trim());
  const missingDNS = state === 'connected' && tailnet?.magicDNS === false;
  const missingHTTPS = state === 'connected' && tailnet?.https === false;
  const [connectionLabel, tone] = connectionStates[state ?? ''] ?? [
    'Connection status unavailable',
    'idle',
  ];

  return (
    <>
      {status?.storageWarning && (
        <p className="warning" role="alert">
          {status.storageWarning}
        </p>
      )}
      {readError && <Retry error={readError} onRetry={() => setRetry((n) => n + 1)} />}
      {!status ? (
        !readError && <p role="status">Loading gateway status…</p>
      ) : (
        <>
          {step === 1 && settings && (
            <section className="panel padded">
              <h2 ref={heading} tabIndex={-1}>
                1. Configure this gateway
              </h2>
              {revisionChanged && (
                <div className="actions">
                  <p role="alert">Gateway settings changed.</p>
                  <Button
                    className="secondary"
                    isDisabled={busy || !!readError}
                    onPress={() => {
                      setDraft(newDraft(status));
                      setMessage('');
                    }}
                  >
                    Reload and discard edits
                  </Button>
                </div>
              )}
              <Form
                onSubmit={(event) => {
                  event.preventDefault();
                  void save(status.settings.connect);
                }}
              >
                <Field
                  label="Tailnet device name"
                  value={settings.hostname}
                  onChange={(hostname) => update({ hostname })}
                  isDisabled={busy || status.settings.connect}
                  isRequired
                  pattern="[a-z0-9](?:(?:[a-z0-9]|-){0,61}[a-z0-9])?"
                />
                <Field
                  label="Tailscale administrators"
                  description="Separate logins with commas. Leave empty to use the account that authorizes this gateway. Tagged gateways need an administrator."
                  value={settings.admins.join(',')}
                  isDisabled={busy}
                  onChange={(value) =>
                    update({
                      admins: value.split(','),
                      openAccess: value.trim() ? false : settings.openAccess,
                    })
                  }
                />
                {noAdmins && (
                  <>
                    <Check
                      isSelected={!!settings.openAccess}
                      isDisabled={busy}
                      onChange={(openAccess) => update({ openAccess })}
                    >
                      Allow all untagged tailnet users to administer this gateway
                    </Check>
                    {settings.openAccess ? (
                      <p className="warning" role="alert">
                        Every untagged user on this tailnet gets full gateway administration,
                        including publishing services and changing administrator access.
                      </p>
                    ) : (
                      needsAdmin && (
                        <p className="warning" role="alert">
                          This gateway has no owner. Enter an administrator login.
                        </p>
                      )
                    )}
                  </>
                )}
                <Field
                  label="Initial ACME registration email"
                  description="You can’t change this here after connecting."
                  isDisabled={busy || status.settings.connect}
                  isRequired
                  type="email"
                  value={settings.email}
                  onChange={(email) => update({ email })}
                />
                <Check
                  isSelected={settings.acceptTerms}
                  isDisabled={busy}
                  onChange={(acceptTerms) => update({ acceptTerms })}
                >
                  I accept the Let's Encrypt subscriber agreement.
                </Check>
                <Link href="https://letsencrypt.org/repository/" target="_blank" rel="noreferrer">
                  Read the subscriber agreement ↗
                </Link>
                <div className="actions">
                  <Button
                    type="submit"
                    isDisabled={
                      busy ||
                      !!readError ||
                      revisionChanged ||
                      !settings.acceptTerms ||
                      (needsAdmin && noAdmins && !settings.openAccess)
                    }
                  >
                    {busy
                      ? 'Saving…'
                      : settings.openAccess && !status.settings.openAccess
                        ? 'Allow all untagged users and continue'
                        : 'Save & continue →'}
                  </Button>
                </div>
              </Form>
            </section>
          )}
          {step === 2 && (
            <section className="panel padded">
              <h2 ref={heading} tabIndex={-1}>
                {sealed ? 'Tailscale connection' : '2. Connect to Tailscale'}
              </h2>
              {!readError && <Status tone={tone}>{connectionLabel}</Status>}
              {tailnet?.error && (
                <p className="error" role="alert">
                  {tailnet.error}
                </p>
              )}
              {needsAdmin && (
                <p className="warning" role="alert">
                  No administrator can access the private dashboard.{' '}
                  {sealed ? (
                    <>
                      Stop the gateway and run offline recovery with{' '}
                      <code>-recover-admin -recover-admins you@example.com</code>. Use your
                      Tailscale login and the existing state directory.
                    </>
                  ) : (
                    'Go back and enter a Tailscale administrator login.'
                  )}
                </p>
              )}
              {state === 'needs-approval' && (
                <p>
                  Ask an administrator to approve this gateway in the{' '}
                  <Link
                    href="https://login.tailscale.com/admin/machines"
                    target="_blank"
                    rel="noreferrer"
                  >
                    Tailscale device list
                  </Link>
                  .
                </p>
              )}
              {(missingDNS || missingHTTPS) && (
                <p>
                  Enable{' '}
                  {missingDNS && missingHTTPS
                    ? 'MagicDNS and HTTPS'
                    : missingDNS
                      ? 'MagicDNS'
                      : 'HTTPS'}{' '}
                  in{' '}
                  <Link
                    href="https://login.tailscale.com/admin/dns"
                    target="_blank"
                    rel="noreferrer"
                  >
                    Tailscale DNS settings
                  </Link>
                  .
                </p>
              )}
              {adminURL && (
                <>
                  <p>Open this URL on a device connected to the gateway’s tailnet.</p>
                  <p className="upstream">
                    <code>{adminURL}</code>
                  </p>
                </>
              )}
              <div className="actions">
                {!sealed && (
                  <Button
                    className="secondary"
                    isDisabled={busy}
                    onPress={() => {
                      // The first tailnet binding can advance the revision while
                      // waiting for an administrator. No form is open in this step.
                      if (needsAdmin) setDraft(newDraft(status));
                      setStep(1);
                      setMessage('');
                    }}
                  >
                    ← Back
                  </Button>
                )}
                {!readError &&
                  (!status.settings.connect ? (
                    <Button isDisabled={busy} onPress={() => save(true)}>
                      Connect to Tailscale →
                    </Button>
                  ) : adminURL ? (
                    <Link className="primary-link" href={adminURL} target="_blank" rel="noreferrer">
                      Open private dashboard
                    </Link>
                  ) : loginURL ? (
                    <Link className="primary-link" href={loginURL} target="_blank" rel="noreferrer">
                      Authorize on Tailscale ↗
                    </Link>
                  ) : waitingForLogin ? (
                    <span role="status">Preparing Tailscale sign-in link. Please wait…</span>
                  ) : needsLogin ? (
                    <Button isDisabled={busy} onPress={() => connect(true)}>
                      {state === 'wrong-tailnet'
                        ? 'Sign in to original tailnet'
                        : 'Sign in to Tailscale ↗'}
                    </Button>
                  ) : ['error', 'not-connected', 'stopped'].includes(state ?? '') ? (
                    <Button isDisabled={busy} onPress={() => connect(false)}>
                      Retry connection
                    </Button>
                  ) : null)}
              </div>
            </section>
          )}
        </>
      )}
      <Notice message={message === status?.storageWarning ? '' : message} />
      <Link href="/password">Change administrator password</Link>
    </>
  );
}

const connectionStates: Record<string, [string, 'ok' | 'warn' | 'error' | 'idle']> = {
  'not-connected': ['Not connected', 'idle'],
  stopped: ['Stopped', 'idle'],
  connecting: ['Connecting…', 'warn'],
  'needs-login': ['Signed out of Tailscale', 'warn'],
  'needs-approval': ['Waiting for device approval', 'warn'],
  'wrong-tailnet': ['Wrong tailnet', 'error'],
  connected: ['Connected to Tailscale', 'ok'],
  error: ['Connection error', 'error'],
};

function LocalPassword({ signedOut }: { signedOut: SignedOut }) {
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  return (
    <section className="panel padded">
      <Form
        onSubmit={async (event) => {
          event.preventDefault();
          const values = new FormData(event.currentTarget);
          const next = String(values.get('next'));
          const issue = passwordIssue(next);
          if (issue) {
            setError(issue);
            return;
          }
          setBusy(true);
          try {
            await api('/api/setup/password', 'POST', { current: values.get('current'), next });
            signedOut('Password changed. Sign in again.');
          } catch (e) {
            if (e instanceof AppliedError) signedOut(e.message + ' Sign in with the new password.');
            else if (e instanceof SessionExpiredError) signedOut('Session expired. Sign in again.');
            else setError((e as Error).message);
          } finally {
            setBusy(false);
          }
        }}
      >
        <Field
          label="Current password"
          name="current"
          type="password"
          autoComplete="current-password"
          isRequired
        />
        <Field
          label="New password"
          name="next"
          type="password"
          description="12–72 UTF-8 bytes"
          autoComplete="new-password"
          isRequired
        />
        <Button type="submit" isDisabled={busy}>
          Change password
        </Button>
      </Form>
      <Notice message={error} />
      <Link href="/">Back to console</Link>
    </section>
  );
}

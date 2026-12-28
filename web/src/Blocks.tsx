import { useEffect, useRef, useState } from 'react';
import { Button, Dialog, Form, Heading, Modal, ModalOverlay } from 'react-aria-components';
import { api, AppliedError } from './api';
import { Field } from './components';

type List = { ips: string[]; revision: number; storageWarning?: string };
type Change = { ip: string; blocked: boolean; revision: number };
type BlockView = { revision?: number; blocksRevision?: number };

// The list and activity API return a revision from the same snapshot as the
// visible entries. Never retarget an open confirmation to a later snapshot.
export function useBlockView<T extends BlockView>(path: string, onAdded?: () => void) {
  const [data, setData] = useState<T>();
  const [pollError, setPollError] = useState('');
  const [error, setError] = useState('');
  const [change, setChange] = useState<Change>();
  const [saving, setSaving] = useState(false);
  const [refreshing, setRefreshing] = useState(false);
  const [refresh, setRefresh] = useState(0);
  const generation = useRef(0);
  const revision = data?.blocksRevision ?? data?.revision;
  const disabled = revision === undefined || !!pollError || saving || refreshing;

  useEffect(() => {
    let active = true;
    let timer: ReturnType<typeof setTimeout>;
    async function poll() {
      try {
        const next = await api<T>(path);
        if (active && refresh === generation.current) {
          setData((prev) => (JSON.stringify(prev) === JSON.stringify(next) ? prev : next));
          setRefreshing(false);
          setPollError('');
        }
      } catch (e) {
        if (active && refresh === generation.current) setPollError((e as Error).message);
      }
      if (active && refresh === generation.current) timer = setTimeout(poll, 5000);
    }
    void poll();
    return () => {
      active = false;
      clearTimeout(timer);
    };
  }, [path, refresh]);

  const conflict = change && (change.revision !== revision || !!pollError);
  useEffect(() => {
    if (conflict && !saving) {
      setChange(undefined);
      setError('IP block status changed or is unavailable. Review it before trying again.');
    }
  }, [conflict, saving]);

  async function save(proposal?: Change) {
    if (disabled || refresh !== generation.current || (proposal && proposal.revision !== revision))
      return;
    setSaving(true);
    setError('');
    // Discard polls started before the write, even if the response is lost.
    generation.current++;
    try {
      const headers = { 'If-Match': String(revision) };
      if (proposal) {
        const { ip, blocked } = proposal;
        await api('/api/blocks', 'PUT', { ip, blocked }, headers);
        if (blocked) onAdded?.();
      } else {
        await api('/api/blocks/retry', 'POST', {}, headers);
      }
    } catch (e) {
      if (e instanceof AppliedError && proposal?.blocked) onAdded?.();
      setError((e as Error).message);
    } finally {
      setChange(undefined);
      setRefreshing(true);
      setRefresh(generation.current);
      setSaving(false);
    }
  }
  const verb = change?.blocked ? 'Block' : 'Unblock';
  const dialog = change && (!conflict || saving) && (
    <ModalOverlay
      isOpen
      isDismissable={!saving}
      isKeyboardDismissDisabled={saving}
      onOpenChange={(open) => {
        if (!open && !saving) setChange(undefined);
      }}
    >
      <Modal>
        <Dialog role="alertdialog">
          <Heading slot="title">
            {verb} {change.ip}?
          </Heading>
          <p>
            {change.blocked
              ? 'All public services will reject new requests from this address or range. Shared addresses may affect multiple users. Existing streams may continue.'
              : 'This removes the block across all public services. Other matching blocks still apply.'}
          </p>
          <div className="actions">
            <Button className="secondary" isDisabled={saving} onPress={() => setChange(undefined)}>
              Cancel
            </Button>
            <Button
              className="danger"
              isDisabled={saving || !!conflict}
              onPress={() => void save(change)}
            >
              {saving ? 'Saving…' : verb + (change.ip.includes('/') ? ' range' : ' IP')}
            </Button>
          </div>
        </Dialog>
      </Modal>
    </ModalOverlay>
  );
  return {
    data,
    pollError,
    error,
    setError,
    dialog,
    disabled,
    review: setChange,
    retry: () => void save(),
  };
}

export function BlockSettings({ disabled }: { disabled: boolean }) {
  const [input, setInput] = useState('');
  const [checking, setChecking] = useState(false);
  const view = useBlockView<List>('/api/blocks', () => setInput(''));
  const { data, pollError } = view;
  const busy = disabled || checking || view.disabled;

  async function preview() {
    if (busy || !data) return;
    setChecking(true);
    view.setError('');
    try {
      const { ip } = await api<{ ip: string }>('/api/blocks/preview', 'POST', { ip: input.trim() });
      if (data.ips.includes(ip)) {
        view.setError(ip + ' is already blocked.');
      } else {
        view.review({ ip, blocked: true, revision: data.revision });
      }
    } catch (e) {
      view.setError((e as Error).message);
    } finally {
      setChecking(false);
    }
  }
  return (
    <section className="panel padded">
      <h2>Blocked IPs</h2>
      <p>Blocks apply to new requests across all public services.</p>
      <Form
        onSubmit={(event) => {
          event.preventDefault();
          void preview();
        }}
      >
        <Field
          label="IP address or range"
          description="For example 203.0.113.9, 198.51.100.0/24, or 2001:db8:1:2::/64."
          isRequired
          isDisabled={busy}
          value={input}
          onChange={setInput}
        />
        <div className="actions">
          <Button type="submit" className="secondary" isDisabled={busy}>
            {checking ? 'Checking…' : 'Block'}
          </Button>
        </div>
      </Form>
      {pollError && (
        <p role="alert">
          Blocked IP status unavailable: {pollError}.{' '}
          {data ? 'Displayed list may be outdated.' : 'The block list has not been verified.'}
        </p>
      )}
      {view.error && view.error !== data?.storageWarning && <p role="alert">{view.error}</p>}
      {data?.storageWarning && (
        <div>
          <p role="alert">{data.storageWarning}</p>
          <Button className="secondary" isDisabled={busy} onPress={view.retry}>
            Retry save
          </Button>
        </div>
      )}
      {!data ? (
        !pollError && <p role="status">Loading blocked IPs…</p>
      ) : data.ips.length ? (
        <table aria-label="Blocked IPs">
          <thead>
            <tr>
              <th>Client IP</th>
              <th>Action</th>
            </tr>
          </thead>
          <tbody>
            {data.ips.map((ip) => (
              <tr key={ip}>
                <td>
                  <code>{ip}</code>
                </td>
                <td>
                  <Button
                    className="secondary"
                    aria-label={'Unblock ' + ip}
                    isDisabled={busy}
                    onPress={() => {
                      view.setError('');
                      view.review({ ip, blocked: false, revision: data.revision });
                    }}
                  >
                    Unblock
                  </Button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      ) : (
        !pollError && <p>No blocked IPs.</p>
      )}
      {view.dialog}
    </section>
  );
}

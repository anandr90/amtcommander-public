import { useState } from 'react';
import { api, RequestError, type Machine } from './api';
import { Button, Dialog, Facts, Notice } from './ui';

export type KvmEnableTarget = Pick<Machine, 'id' | 'name' | 'address'> & {
  listenerStatus: 'enabled' | 'disabled';
};

export function KvmEnableDialog({ target, allowed, onClose, onEnabled, onRefresh }: {
  target: KvmEnableTarget;
  allowed: boolean;
  onClose: () => void;
  onEnabled: (machine: Machine) => void;
  onRefresh: () => Promise<void>;
}) {
  const [allowListener, setAllowListener] = useState(false);
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState('');
  const needsListener = target.listenerStatus === 'disabled';
  const canSubmit = allowed && !busy && (!needsListener || allowListener);

  async function enable() {
    if (!canSubmit) return;
    setBusy(true);
    setProblem('');
    try {
      onEnabled(await api.enableKvm(target.id, target.address, needsListener && allowListener));
    } catch (error) {
      setProblem(error instanceof RequestError ? error.message : 'The server response was lost. Check the machine’s current KVM and listener settings before trying again.');
      void onRefresh();
    } finally {
      setBusy(false);
    }
  }

  return (
    <Dialog title="Enable KVM?" onClose={onClose} closeDisabled={busy}>
      <Facts rows={[
        ['Machine', <strong>{target.name}</strong>],
        ['AMT address', <code>{target.address}</code>],
      ]} />
      <p>Enable Remote Desktop (KVM) in AMT. Select Connect when the machine is on to start a session. Any firmware consent requirement still applies.</p>
      {needsListener && <>
        <Notice title="Shared redirection listener" tone="warn">
          Enabling this listener may also make already enabled Serial-over-LAN (SOL) or IDE Redirection (IDE-R) reachable.
        </Notice>
        <label className="checkbox-label listener-confirmation">
          <input type="checkbox" checked={allowListener} disabled={busy || !allowed} onChange={(event) => setAllowListener(event.target.checked)} />
          Also enable the AMT redirection listener
        </label>
      </>}
      {!allowed && !busy && <Notice title="Machine details or KVM readiness changed" tone="warn">Close this dialog and review the current settings.</Notice>}
      {problem && <Notice title="KVM enable request failed" tone="danger">{problem}</Notice>}
      <div className="actions">
        <Button autoFocus disabled={busy} onClick={onClose}>Cancel</Button>
        <Button variant="primary" disabled={!canSubmit} onClick={() => void enable()}>{busy ? 'Enabling…' : 'Enable KVM'}</Button>
      </div>
    </Dialog>
  );
}

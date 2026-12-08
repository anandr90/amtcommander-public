import { useState, type ReactNode } from 'react';
import { api, errorMessage, type Machine, type Profile } from './api';
import { capabilityLabel, checkCopy, powerLabel } from './presentation';
import { Button, Chip, Dialog, Facts, Icon, Notice, ObservationTime } from './ui';

function inventoryLabel(key: string): string {
  const labels: Record<string, string> = { uuid: 'Hardware UUID', firmware: 'AMT firmware', firmwareVersion: 'AMT firmware', serial: 'Serial number', serialNumber: 'Serial number', model: 'Model', manufacturer: 'Manufacturer' };
  if (Object.hasOwn(labels, key)) return labels[key];
  const label = key.replace(/([a-z])([A-Z])/g, '$1 $2').replace(/[_-]+/g, ' ');
  return label.charAt(0).toUpperCase() + label.slice(1);
}

export function Details({ machine, profile, historyUrl, retrying, retryError, onRetry, onEdit, onRemove }: {
  machine: Machine; profile?: Profile; historyUrl?: string; retrying: boolean; retryError?: string; onRetry: () => void; onEdit: () => void; onRemove: (removed: Machine) => void;
}) {
  const [deleting, setDeleting] = useState<Machine>();
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState('');
  async function remove(target: Machine) {
    setBusy(true);
    setProblem('');
    try {
      await api.removeMachine(target);
      setDeleting(undefined);
      onRemove(target);
    } catch (error) {
      setProblem(errorMessage(error));
    } finally {
      setBusy(false);
    }
  }
  const current = machine.status === 'verified' && machine.lastResult === 'success' && machine.capabilitiesCurrent !== false;
  const inventory = Object.entries(machine.inventory ?? {});
  const verification = machine.status === 'pending'
    ? 'Pending verification'
    : current ? 'Verified' : machine.status === 'verified' && machine.lastResult === 'success' ? 'Stale' : 'Needs attention';
  const reachability = machine.lastResult === 'success' ? (current ? 'Reachable' : 'Last seen reachable')
    : machine.lastResult === 'unreachable' ? 'Unreachable'
      : machine.lastResult === 'auth' || machine.lastResult === 'trust' || machine.lastResult === 'identity' ? 'Responded' : 'Unverified';

  return (
    <section className="details details-editorial" aria-label="Machine details">
      <div className="details-grid">
        <section className="detail-card detail-panel" aria-labelledby="connection-heading">
          <header className="section-heading">
            <span className="section-icon"><Icon name="activity" /></span>
            <h2 id="connection-heading">Connection</h2>
          </header>
          {machine.lastResult !== 'success' && machine.lastResult !== 'unknown' && <Notice title={checkCopy[machine.lastResult].title} tone={checkCopy[machine.lastResult].tone}>
            {machine.lastResult === 'unreachable' ? 'The management interface did not respond to the last attempt.' : checkCopy[machine.lastResult].detail}
          </Notice>}
          {machine.profilePaused && <Notice title="Shared login verification paused" tone="warn">Review the login in the AMT login library or run a new check for this machine.</Notice>}
          {retryError && <Notice title="Connection check could not be requested" tone="danger">{retryError}</Notice>}
          <Facts rows={[
            ['Verification', <Chip tone={current ? 'good' : 'warn'}>{verification}</Chip>],
            ['AMT address', <code>{machine.address}</code>],
            ['AMT reachability', reachability],
            ['AMT login', machine.profileId ? `Shared · ${profile?.name ?? 'Saved login'}` : 'This machine only'],
            ['Last attempt', <ObservationTime value={machine.lastAttemptAt} />],
            ['Last authenticated', <ObservationTime value={machine.lastSuccessAt} />],
            [current ? 'Next check' : 'Next retry', retrying ? 'Check requested' : <ObservationTime value={machine.nextRetryAt} />],
          ]} />
          <div className="detail-actions">
            <Button icon="edit" onClick={onEdit}>Edit machine</Button>
            <Button icon="refresh" disabled={retrying} onClick={onRetry}>{retrying ? 'Checking…' : 'Retry now'}</Button>
            <Button className="detail-delete" icon="trash" variant="quiet" onClick={() => { setDeleting(machine); setProblem(''); }}>Delete machine</Button>
          </div>
        </section>
        <section className="detail-card detail-panel" aria-labelledby="status-heading">
          <header className="section-heading">
            <span className="section-icon"><Icon name="desktop" /></span>
            <h2 id="status-heading">Power and consoles</h2>
          </header>
          <Facts rows={[
            ['Current power', <Chip tone={machine.power === 'on' ? 'good' : machine.power === 'off' ? 'neutral' : 'warn'}>{powerLabel(machine.power)}</Chip>],
            ['Power observed', <ObservationTime value={machine.powerObservedAt} />],
            ...(machine.power === 'unknown' && machine.lastKnownPower && machine.lastKnownPower !== 'unknown'
              ? [['Last known power', <>{powerLabel(machine.lastKnownPower)} · <ObservationTime value={machine.lastKnownPowerAt} /></>]] as Array<[string, ReactNode]>
              : []),
            ['Remote Desktop (KVM)', capabilityLabel(machine, 'desktop')],
            ['Serial-over-LAN (SOL)', capabilityLabel(machine, 'serial')],
            ['Redirection listener', current && machine.capabilities?.listenerStatus === 'enabled' ? 'Enabled'
              : current && machine.capabilities?.listenerStatus === 'disabled' ? 'Disabled' : 'Unverified'],
            ['Capabilities observed', <ObservationTime value={machine.capabilitiesObservedAt} />],
          ]} />
          {historyUrl && <a className="button" href={historyUrl} target="_blank" rel="noopener noreferrer"><Icon name="external" />Open Grafana history</a>}
        </section>
      </div>
      <section className="detail-card detail-panel inventory-card" aria-labelledby="inventory-heading">
        <header className="section-heading">
          <span className="section-icon"><Icon name="server" /></span>
          <div><h2 id="inventory-heading">Hardware inventory</h2>
            <p>{inventory.length === 0 ? 'No inventory has been reported.'
              : machine.inventoryObservedAt ? <>{current ? 'Observed' : 'Last known · observed'} <ObservationTime value={machine.inventoryObservedAt} /></>
                : current ? 'Reported by the AMT interface.' : 'Last known inventory.'}</p>
          </div>
        </header>
        {inventory.length > 0 && <Facts rows={inventory.map(([key, value]) => [inventoryLabel(key), <>
          <code>{value}</code>
          {machine.inventoryFieldObservedAt?.[key] && machine.inventoryFieldObservedAt[key] !== machine.inventoryObservedAt
            && <small className="field-observed">Observed <ObservationTime value={machine.inventoryFieldObservedAt[key]} /></small>}
        </>])} />}
      </section>
      {deleting && <Dialog title="Delete machine?" onClose={() => setDeleting(undefined)} closeDisabled={busy}>
        <Facts rows={[
          ['Machine', <strong>{deleting.name}</strong>],
          ['AMT address', <code>{deleting.address}</code>],
        ]} />
        <p>Remove this machine from the shared fleet for everyone?</p>
        <p>Polling stops, open consoles close, and any login saved only for this machine is removed. Shared logins and power history stay saved. The machine’s power and firmware settings stay unchanged.</p>
        {problem && <Notice title="Machine could not be deleted" tone="danger">{problem}</Notice>}
        <div className="actions">
          <Button autoFocus disabled={busy} onClick={() => setDeleting(undefined)}>Cancel</Button>
          <Button variant="danger" icon="trash" disabled={busy} onClick={() => void remove(deleting)}>{busy ? 'Deleting…' : 'Delete machine'}</Button>
        </div>
      </Dialog>}
    </section>
  );
}

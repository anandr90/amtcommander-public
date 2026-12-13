import { ChevronRight, CircleAlert, CircleCheck, CircleMinus, Clock3, Monitor, RefreshCw, SquareTerminal } from 'lucide-react';
import { useEffect, useState, type MouseEvent } from 'react';
import type { Machine } from './api';
import { powerLabel } from './presentation';
import { Button, Notice, type Tone } from './ui';
import './fleet-overview.css';

export function machineVerification(machine: Machine, stale = false): { label: string; tone: Tone } {
  if (stale) return { label: 'Unverified', tone: 'neutral' };
  if (machine.profilePaused) return { label: 'Login paused', tone: 'warn' };
  if (machine.status === 'pending') return { label: 'Pending', tone: 'warn' };
  if (machine.status === 'attention' || machine.lastResult !== 'success') return { label: 'Needs attention', tone: 'danger' };
  if (machine.capabilitiesCurrent === false) return { label: 'Stale', tone: 'neutral' };
  return { label: 'Verified', tone: 'good' };
}

type MachineView = 'desktop' | 'serial' | 'details';

export const formatIndex = (index: number) => String(index + 1).padStart(2, '0');
export const machineLink = (machine: Machine, view?: MachineView) =>
  '#/machines/' + encodeURIComponent(machine.id) + '/' + (view ?? (machine.status === 'verified' ? 'desktop' : 'details'));

const verificationIcons = { good: CircleCheck, warn: Clock3, danger: CircleAlert, neutral: CircleMinus };
const absoluteTime = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'medium' });

function VerificationAge({ at, now }: { at?: string | null; now: number }) {
  const timestamp = at ? Date.parse(at) : NaN;
  if (!at || !Number.isFinite(timestamp)) return <><span aria-hidden="true">—</span><span className="sr-only">{at ? 'Verification time unavailable' : 'Never verified'}</span></>;
  const seconds = Math.max(0, Math.floor((now - timestamp) / 1000));
  const age = seconds < 60 ? seconds + 's'
    : seconds < 3600 ? Math.floor(seconds / 60) + 'm'
      : seconds < 86400 ? Math.floor(seconds / 3600) + 'h' : Math.floor(seconds / 86400) + 'd';
  return <time dateTime={at} title={absoluteTime.format(timestamp)}>{age} ago</time>;
}

export function FleetOverview({ machines, loaded, problem, allowAdd, chooseMachine, addMachine, retryMachine, retryingIds, retryError }: {
  machines: Machine[]; loaded: boolean; problem: boolean; allowAdd: boolean;
  chooseMachine: (machine: Machine, view?: MachineView) => void; addMachine: () => void;
  retryMachine: (machine: Machine) => Promise<void>; retryingIds?: Set<string>; retryError?: string;
}) {
  const [now, setNow] = useState(Date.now);
  const hasMachines = machines.length > 0;
  useEffect(() => {
    if (!hasMachines) return;
    const timer = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, [hasMachines]);

  function open(event: MouseEvent<HTMLAnchorElement>, machine: Machine, view?: MachineView) {
    if (event.button === 0 && !event.metaKey && !event.altKey && !event.ctrlKey && !event.shiftKey) {
      event.preventDefault();
      chooseMachine(machine, view);
    }
  }

  if (!loaded && !hasMachines) return problem ? null : <div className="loading" role="status">Loading fleet…</div>;
  return (
    <section className="fleet-overview" aria-labelledby="inventory-heading">
      <header className="fleet-overview-heading">
        <h2 id="inventory-heading">{hasMachines ? 'Machines' : 'Add your first machine'}</h2>
        {hasMachines && <Button icon="plus" className="fleet-overview-add" variant="primary" onClick={addMachine} disabled={!allowAdd}>Add machine</Button>}
      </header>
      {retryError && <div className="fleet-overview-error"><Notice title="Connection check could not be requested" tone="danger">{retryError}</Notice></div>}
      {hasMachines ? (
        <table className="fleet-overview-table" role="table" aria-label="Machine inventory">
          <thead role="rowgroup"><tr role="row">
            <th role="columnheader" scope="col">Machine</th>
            <th role="columnheader" scope="col">AMT address</th>
            <th role="columnheader" scope="col">Verification</th>
            <th role="columnheader" scope="col">Power</th>
            <th role="columnheader" scope="col">Last verified</th>
            <th role="columnheader" scope="col">Open console</th>
          </tr></thead>
          <tbody role="rowgroup">{machines.map(machine => {
            const verification = machineVerification(machine, problem);
            const VerificationIcon = verificationIcons[verification.tone];
            const power = problem || machine.status !== 'verified' || machine.lastResult !== 'success' || machine.profilePaused
              ? 'unknown' : machine.power;
            const pending = machine.status === 'pending';
            const shortcuts = verification.tone === 'good';
            const retrying = retryingIds?.has(machine.id) ?? false;

            return <tr key={machine.id} className="fleet-overview-row" role="row">
              <th className="fleet-overview-name" scope="row" role="rowheader">
                <a href={machineLink(machine)} aria-label={'Open ' + machine.name} onClick={event => open(event, machine)}>{machine.name}</a>
              </th>
              <td className="fleet-overview-address" role="cell"><code>{machine.address}</code></td>
              <td className={'fleet-overview-verification verification-' + verification.tone} role="cell">
                <span><VerificationIcon size={15} aria-hidden="true" />{verification.label}</span>
              </td>
              <td className={'fleet-overview-power power-' + power} role="cell">
                <span><span className="sr-only">Power </span>{powerLabel(power)}</span>
              </td>
              <td className="fleet-overview-age" role="cell"><VerificationAge at={machine.lastSuccessAt} now={now} /></td>
              <td className={'fleet-overview-actions' + (pending ? ' has-retry' : '')} role="cell">
                <div className="fleet-overview-action-list">
                  {pending && <button type="button" className="fleet-overview-retry" disabled={problem || retrying}
                    aria-label={(retrying ? 'Checking ' : 'Retry now for ') + machine.name} onClick={() => void retryMachine(machine)}>
                    <RefreshCw size={14} aria-hidden="true" />{retrying ? 'Checking…' : 'Retry now'}
                  </button>}
                  {shortcuts && machine.capabilities?.desktop !== false && <a href={machineLink(machine, 'desktop')}
                    aria-label={'Open Desktop for ' + machine.name} title="Open Desktop" onClick={event => open(event, machine, 'desktop')}><Monitor size={16} aria-hidden="true" /></a>}
                  {shortcuts && machine.capabilities?.serial !== false && <a href={machineLink(machine, 'serial')}
                    aria-label={'Open Serial for ' + machine.name} title="Open Serial" onClick={event => open(event, machine, 'serial')}><SquareTerminal size={16} aria-hidden="true" /></a>}
                  <ChevronRight className="fleet-overview-chevron" size={16} aria-hidden="true" />
                </div>
              </td>
            </tr>;
          })}</tbody>
        </table>
      ) : <div className="fleet-overview-empty">
        <p>Connect an Intel AMT host to manage power and open its remote consoles.</p>
        <Button variant="primary" className="fleet-overview-add" icon="plus" onClick={addMachine} disabled={!allowAdd}>Add machine</Button>
      </div>}
    </section>
  );
}

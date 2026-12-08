import { ArrowRight } from 'lucide-react';
import type { MouseEvent } from 'react';
import type { Machine } from './api';
import { powerLabel } from './presentation';
import { Button, type Tone } from './ui';

export function machineVerification(machine: Machine, stale = false): { label: string; tone: Tone } {
  if (stale) return { label: 'Unverified', tone: 'neutral' };
  if (machine.profilePaused) return { label: 'Login paused', tone: 'warn' };
  if (machine.status === 'pending') return { label: 'Pending', tone: 'warn' };
  if (machine.status === 'attention' || machine.lastResult !== 'success') return { label: 'Needs attention', tone: 'danger' };
  if (machine.capabilitiesCurrent === false) return { label: 'Stale', tone: 'neutral' };
  return { label: 'Verified', tone: 'good' };
}

export const formatIndex = (index: number) => String(index + 1).padStart(2, '0');
export const machineLink = (machine: Machine) => '#/machines/' + encodeURIComponent(machine.id) + '/' + (machine.status === 'verified' ? 'desktop' : 'details');

export function FleetOverview({ machines, loaded, problem, allowAdd, remembered, chooseMachine, addMachine }: {
  machines: Machine[]; loaded: boolean; problem: boolean; allowAdd: boolean; remembered?: string;
  chooseMachine: (machine: Machine) => void; addMachine: () => void;
}) {
  const active = machines.some(item => item.id === remembered) ? remembered : machines[0]?.id;
  const open = (e: MouseEvent<HTMLAnchorElement>, m: Machine) => {
    if (e.button === 0 && !e.metaKey && !e.altKey && !e.ctrlKey && !e.shiftKey) {
      e.preventDefault(); chooseMachine(m);
    }
  };
  if (!loaded && !machines.length) return problem ? null : <div className="loading" role="status">Loading fleet…</div>;
  return (
    <section className="fleet-overview" aria-labelledby="inventory-heading">
      <div className="inventory-heading">
        <div><p className="eyebrow">01 <span>/</span> Inventory</p>
          <h2 id="inventory-heading">{machines.length ? 'Machines' : 'Add your first machine'}</h2>
        </div>
        {machines.length > 0 && <Button icon="plus" variant="primary" onClick={addMachine} disabled={!allowAdd}>Add machine</Button>}
      </div>
      {machines.length ? (
        <table className="machine-inventory" aria-label="Machine inventory">
          <thead><tr><th scope="col">No.</th><th scope="col">Machine</th><th scope="col">AMT address</th><th scope="col">Verification</th><th scope="col">Power</th><th scope="col"><span className="sr-only">Open</span></th></tr></thead>
          <tbody>{machines.map((m, i) => {
            const verification = machineVerification(m, problem);
            const power = problem || m.status !== 'verified' || m.lastResult !== 'success' || m.profilePaused ? 'unknown' : m.power;
            return <tr key={m.id} className={m.id === active ? 'marked' : undefined}>
              <td className="inventory-index"><span>{formatIndex(i)}</span></td>
              <th scope="row" className="inventory-name"><a href={machineLink(m)} aria-label={'Open ' + m.name} onClick={e => open(e, m)}>{m.name}</a></th>
              <td className="inventory-address"><code>{m.address}</code></td>
              <td className={'inventory-verification flag flag-' + verification.tone}><span>{verification.label}</span></td>
              <td className={'inventory-power flag flag-power-' + power}><span><span className="sr-only">Power </span>{powerLabel(power)}</span></td>
              <td className="inventory-arrow" aria-hidden="true"><ArrowRight size={21} /></td>
            </tr>;
          })}</tbody>
        </table>
      ) : <div className="inventory-empty">
        <div className="empty-fleet-index" aria-hidden="true">00</div>
        <div><p>Connect an Intel AMT host to manage power and open its remote consoles.</p>
          <Button variant="primary" icon="plus" onClick={addMachine} disabled={!allowAdd}>Add machine</Button></div>
      </div>}
    </section>
  );
}

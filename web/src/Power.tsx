import { useEffect, useRef, useState } from 'react';
import { api, errorMessage, RequestError, type Machine, type Operation, type PowerAction } from './api';
import { actionLabels, powerLabel, supportedActions } from './presentation';
import { Button, Chip, Dialog, Facts, Icon, Notice, ObservationTime, type Tone } from './ui';

export interface PowerIntent {
  machineId: string;
  name: string;
  address: string;
  action: PowerAction;
  key: string;
}

const outcomes: Record<Operation['status'], { label: string; tone: Tone; detail: string }> = {
  pending: { label: 'Pending dispatch', tone: 'neutral', detail: 'The server recorded the request and is processing it.' },
  accepted: { label: 'Command accepted', tone: 'warn', detail: 'AMT accepted the command. Waiting for a state observation.' },
  confirmed: { label: 'Outcome confirmed', tone: 'good', detail: 'The server observed the requested result.' },
  failed: { label: 'Command failed', tone: 'danger', detail: 'The server could not complete the command.' },
  unknown: { label: 'Outcome unknown', tone: 'warn', detail: 'The command may have reached the device. Check the machine before sending another command.' },
};

const reconciliationWindow = 60_000;

export function operationNeedsObservation(operation: Operation) {
  if (operation.status === 'pending') return true;
  if (operation.status !== 'accepted' && operation.status !== 'unknown') return false;
  const created = Date.parse(operation.createdAt ?? '');
  return !operation.observedAt && (!Number.isFinite(created) || Date.now() - created < reconciliationWindow);
}

export function operationActive(operation: Operation | undefined) {
  return Boolean(operation && operation.status !== 'unknown' && operationNeedsObservation(operation));
}

export function PowerMenu({ machine, operation, disabled, onAction }: { machine: Machine; operation?: Operation; disabled?: boolean; onAction: (action: PowerAction) => void }) {
  const [open, setOpen] = useState(false);
  const container = useRef<HTMLDivElement>(null);
  const trigger = useRef<HTMLButtonElement>(null);
  const actions = supportedActions(machine);
  const enabled = !disabled && actions.length > 0 && !operationActive(operation);

  useEffect(() => {
    if (!open) return;
    function dismiss(event: PointerEvent) {
      if (event.target instanceof Node && !container.current?.contains(event.target)) setOpen(false);
    }
    function onKey(event: KeyboardEvent) {
      if (event.key !== 'Escape') return;
      setOpen(false);
      trigger.current?.focus();
    }
    window.addEventListener('pointerdown', dismiss);
    window.addEventListener('keydown', onKey);
    return () => {
      window.removeEventListener('pointerdown', dismiss);
      window.removeEventListener('keydown', onKey);
    };
  }, [open]);

  return (
    <div className="power-menu" ref={container}>
      <button type="button" className="button power-trigger" ref={trigger} disabled={!enabled} aria-expanded={open && enabled} aria-controls={open && enabled ? 'power-choices' : undefined} onClick={() => setOpen(!open)}>
        <Icon name="power" />Power<Icon name="down" />
      </button>
      {open && enabled && <div className="action-popover" id="power-choices" aria-label="Power actions">
        {actions.map((action) => <Button key={action} variant="quiet" onClick={() => { setOpen(false); onAction(action); }}>{actionLabels[action]}</Button>)}
      </div>}
    </div>
  );
}

export function PowerDialog({ intent, allowed, targetMatches, onClose, onReceipt }: {
  intent: PowerIntent; allowed: boolean; targetMatches: boolean; onClose: () => void; onReceipt: (operation: Operation) => void;
}) {
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState('');
  const [uncertain, setUncertain] = useState(false);
  const action = actionLabels[intent.action];

  async function send() {
    if (busy || !targetMatches || (!allowed && !uncertain)) return;
    setBusy(true);
    setProblem('');
    try {
      onReceipt(await api.power(intent.machineId, intent.action, intent.address, intent.key));
    } catch (error) {
      setUncertain(uncertain || !(error instanceof RequestError) || error.status >= 500);
      setProblem(errorMessage(error));
    } finally {
      setBusy(false);
    }
  }

  return (
    <Dialog title={action} onClose={onClose} closeDisabled={busy}>
      <Facts rows={[
        ['Machine', <strong>{intent.name}</strong>],
        ['AMT address', <code>{intent.address}</code>],
      ]} />
      {intent.action !== 'on' && <Notice title={intent.action === 'off' ? 'This can interrupt services and cause data loss.' : 'This will interrupt services running on the machine.'} tone="warn" />}
      {!targetMatches && <Notice title="The machine changed while this dialog was open." tone="warn">Close the dialog and verify the current machine details.</Notice>}
      {targetMatches && !allowed && !uncertain && <Notice title="This action is currently unavailable." tone="warn">Check the machine’s current power and connection status.</Notice>}
      {problem && <Notice title={uncertain ? 'The app could not retrieve a receipt' : 'Power command could not be submitted'} tone="danger">
        {uncertain ? 'Retry submission uses the same request ID. Check the machine before issuing a separate command.' : problem}
      </Notice>}
      <div className="actions">
        <Button autoFocus disabled={busy} onClick={onClose}>Cancel</Button>
        <Button disabled={busy || !targetMatches || (!allowed && !uncertain)} variant={intent.action === 'on' ? 'primary' : 'danger'} icon="power" onClick={() => void send()}>
          {busy ? 'Submitting…' : uncertain ? 'Retry submission' : action}
        </Button>
      </div>
    </Dialog>
  );
}

export function PowerReceipt({ operation, refreshFailed }: { operation: Operation; refreshFailed: boolean }) {
  const outcome = outcomes[operation.status];
  const detail = operation.status === 'accepted' && operation.observedAt
    ? operation.action === 'restart'
      ? 'AMT accepted the command. The observed power state cannot confirm a restart.'
      : 'AMT accepted the command. The observed power state has no confirmed transition.'
    : operation.status === 'accepted' && !operationNeedsObservation(operation)
      ? 'AMT accepted the command. The server did not observe a confirming result.'
      : outcome.detail;
  return (
    <aside className="power-receipt" aria-label="Power receipt" aria-live="polite">
      <div>
        <div className="receipt-heading"><Icon name="power" /><strong>{actionLabels[operation.action]}</strong><Chip tone={outcome.tone}>{outcome.label}</Chip></div>
        <p>{refreshFailed ? 'Waiting to reconnect to the server for the latest receipt.' : detail}</p>
        {operation.observedPower && operation.observedPower !== 'unknown' && <p>Observed power: <strong>{powerLabel(operation.observedPower)}</strong>{operation.observedAt && <> · <ObservationTime value={operation.observedAt} /></>}</p>}
      </div>
      <span className="receipt-id" title={operation.id}>Receipt <code>{operation.id}</code>{operation.targetAddress && <small className="receipt-address">AMT address <code>{operation.targetAddress}</code></small>}</span>
    </aside>
  );
}

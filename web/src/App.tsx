import { lazy, Suspense, useCallback, useEffect, useRef, useState } from 'react';
import { api, errorMessage, grafanaLink, RequestError, type Config, type Machine, type Operation, type PowerAction, type Profile } from './api';
import { Details } from './Details';
import { KvmEnableDialog, type KvmEnableTarget } from './KvmEnable';
import { MachineEditor } from './MachineEditor';
import { PowerDialog, PowerMenu, PowerReceipt, operationActive, operationNeedsObservation, type PowerIntent } from './Power';
import { kvmEnableListenerStatus, machineIndicator, sessionUnavailable, supportedActions } from './presentation';
import { Profiles } from './Profiles';
import { Button, Chip, Icon, Notice, type IconName } from './ui';

const ConsoleSession = lazy(async () => {
  const module = await import('./session/ConsoleSession');
  return { default: module.ConsoleSession };
});

type View = 'desktop' | 'serial' | 'details';
type Page = 'machine' | 'add' | 'edit' | 'profiles';

const views: Array<{ id: View; label: string; icon: IconName }> = [
  { id: 'desktop', label: 'Desktop', icon: 'desktop' },
  { id: 'serial', label: 'Serial', icon: 'serial' },
  { id: 'details', label: 'Details', icon: 'info' },
];

function useFleet() {
  const [config, setConfig] = useState<Config>();
  const [loaded, setLoaded] = useState(false);
  const [machines, setMachines] = useState<Machine[]>([]);
  const [profiles, setProfiles] = useState<Profile[]>([]);
  const [problem, setProblem] = useState('');
  const [boot, setBoot] = useState(0);
  const [signIn, setSignIn] = useState(false);
  const currentRequest = useRef(0);

  const refresh = useCallback(async (signal?: AbortSignal) => {
    const serial = ++currentRequest.current;
    try {
      const [nextMachines, nextProfiles] = await Promise.all([api.machines(signal), api.profiles(signal)]);
      if (serial !== currentRequest.current || signal?.aborted) return;
      setMachines(nextMachines ?? []);
      setProfiles(nextProfiles ?? []);
      setLoaded(true);
      setSignIn(false);
      setProblem('');
    } catch (error) {
      if (serial === currentRequest.current && !signal?.aborted) {
        setSignIn(error instanceof RequestError && error.status === 401);
        setProblem(errorMessage(error));
      }
    }
  }, []);

  useEffect(() => {
    const controller = new AbortController();
    let timer: number;
    async function poll() {
      await refresh(controller.signal);
      if (!controller.signal.aborted) timer = window.setTimeout(() => void poll(), 2500);
    }
    async function start() {
      try {
        const settings = await api.config(controller.signal);
        if (controller.signal.aborted) return;
        setConfig(settings);
        await poll();
      } catch (error) {
        if (!controller.signal.aborted) {
          setSignIn(error instanceof RequestError && error.status === 401);
          setProblem(errorMessage(error));
        }
      }
    }
    void start();
    return () => { controller.abort(); window.clearTimeout(timer); };
  }, [boot, refresh]);

  function acceptMachine(machine: Machine) {
    setMachines((current) => current.some((item) => item.id === machine.id)
      ? current.map((item) => item.id === machine.id ? machine : item) : [...current, machine]);
    void refresh();
  }

  function acceptProfile(profile: Profile) {
    setProfiles((current) => current.some((item) => item.id === profile.id)
      ? current.map((item) => item.id === profile.id ? profile : item) : [...current, profile]);
    void refresh();
  }

  function removeMachine(id: string) {
    setMachines(current => current.filter(item => item.id !== id));
    void refresh();
  }

  function removeProfile(profile: Profile) {
    setProfiles((current) => current.filter((item) => item.id !== profile.id));
    void refresh();
  }

  return { config, loaded, machines, profiles, problem, signIn, refresh, acceptMachine, acceptProfile, removeProfile, removeMachine, retryBoot: () => { setProblem(''); setBoot((current) => current + 1); } };
}

function usePowerReceipts() {
  const [receipts, setReceipts] = useState<Record<string, Operation>>({});
  const [problems, setProblems] = useState<Record<string, boolean>>({});
  const activeIds = Object.values(receipts).filter(operationNeedsObservation).map(({ id }) => id).sort().join(',');
  const save = useCallback((operation: Operation) => {
    setReceipts((current) => ({ ...current, [operation.machineId]: operation }));
  }, []);

  useEffect(() => {
    if (!activeIds) return;
    const ids = activeIds.split(',');
    const controller = new AbortController();
    let timer: number;
    async function poll() {
      await Promise.all(ids.map(async (id) => {
        try {
          const operation = await api.operation(id, controller.signal);
          if (controller.signal.aborted) return;
          save(operation);
          setProblems((current) => ({ ...current, [id]: false }));
        } catch {
          if (!controller.signal.aborted) setProblems((current) => ({ ...current, [id]: true }));
        }
      }));
      if (!controller.signal.aborted) timer = window.setTimeout(() => void poll(), 1500);
    }
    timer = window.setTimeout(() => void poll(), 750);
    return () => { controller.abort(); window.clearTimeout(timer); };
  }, [activeIds, save]);

  return { receipts, problems, save };
}

export function App() {
  const fleet = useFleet();
  const power = usePowerReceipts();
  const [page, setPage] = useState<Page>('machine');
  const [selected, setSelected] = useState<string>();
  const [view, setView] = useState<View>();
  const [collapsed, setCollapsed] = useState(() => window.matchMedia('(max-width: 760px)').matches);
  const [expanded, setExpanded] = useState(false);
  const [intent, setIntent] = useState<PowerIntent>();
  const [retry, setRetry] = useState<Record<string, { before?: string | null; until: number; problem?: string }>>({});
  const [feedback, setFeedback] = useState('');
  const machine = selected ? fleet.machines.find((item) => item.id === selected) : fleet.machines[0];
  const initialMachineId = !selected || (fleet.loaded && !machine) ? fleet.machines[0]?.id : undefined;
  useEffect(() => { if (initialMachineId) setSelected(initialMachineId); }, [initialMachineId]);
  const activeView = view ?? (machine?.status === 'verified' ? 'desktop' : 'details');
  const fleetHidden = expanded || collapsed;
  const machinePage = page === 'machine' && Boolean(machine);
  const receipt = machine && power.receipts[machine.id];
  const retryState = machine && retry[machine.id];
  const retrying = Boolean(retryState && !retryState.problem && machine?.lastAttemptAt === retryState.before && retryState.until > Date.now());
  const title = machinePage || page === 'edit' ? machine?.name : page === 'add' ? 'Add machine' : page === 'profiles' ? 'AMT logins' : 'Machines';
  const showAddress = (machinePage || page === 'edit') && machine;
  const indicator = machine ? machineIndicator(machine) : undefined;

  function openPage(next: Page) {
    setPage(next);
    setExpanded(false);
    setFeedback('');
  }

  function chooseMachine(item: Machine, nextView?: View) {
    setSelected(item.id);
    setView(nextView ?? (item.status === 'verified' ? 'desktop' : 'details'));
    if (window.matchMedia('(max-width: 760px)').matches) setCollapsed(true);
    openPage('machine');
  }

  function acceptMachine(saved: Machine) {
    fleet.acceptMachine(saved);
    chooseMachine(saved, 'details');
    setFeedback(page === 'edit' ? 'Machine updated' : 'Machine saved');
  }

  async function retryMachine() {
    if (!machine || retrying) return;
    const id = machine.id;
    const before = machine.lastAttemptAt;
    setRetry((current) => ({ ...current, [id]: { before, until: Date.now() + 20000 } }));
    try {
      await api.retry(id);
      void fleet.refresh();
    } catch (error) {
      setRetry((current) => ({ ...current, [id]: { until: 0, problem: errorMessage(error) } }));
    }
  }

  function requestPower(action: PowerAction) {
    if (!machine || fleet.problem || operationActive(receipt)) return;
    setIntent({ machineId: machine.id, name: machine.name, address: machine.address, action, key: window.crypto.randomUUID() });
  }

  return (
    <div className={`app-shell ${fleetHidden ? 'fleet-hidden' : ''} ${expanded ? 'console-expanded' : ''}`}>
      <aside className="sidebar" id="fleet" aria-label="Fleet" hidden={fleetHidden}>
        <div className="brand"><span className="brand-mark"><Icon name="terminal" /></span><span>AMTCommander</span></div>
        <div className="fleet-content">
          <div className="fleet-heading"><h2>Machines <span>{fleet.machines.length}</span></h2><Button icon="plus" variant="quiet" className="icon-button" aria-label="Add machine" title="Add machine" disabled={!fleet.config} onClick={() => openPage('add')} /></div>
          {fleet.machines.length === 0 && <p className="fleet-empty">{fleet.loaded ? 'No machines yet' : 'Loading fleet…'}</p>}
          <ul className="fleet-list">
            {fleet.machines.map((item) => {
              const status = machineIndicator(item);
              return (
                <li key={item.id}>
                  <button type="button" className="fleet-machine" aria-current={machine?.id === item.id && (page === 'machine' || page === 'edit') ? 'page' : undefined} onClick={() => chooseMachine(item)}>
                    <Icon name="server" />
                    <span className="fleet-machine-label"><strong>{item.name}</strong><span className="fleet-address">{item.address}</span><span className={`fleet-status ${status.tone}`}><span className="chip-dot" />{status.label}</span></span>
                  </button>
                </li>
              );
            })}
          </ul>
        </div>
        <div className="fleet-footer">
          <button type="button" className="fleet-library" aria-current={page === 'profiles' ? 'page' : undefined} disabled={!fleet.config} onClick={() => openPage('profiles')}><Icon name="key" />AMT logins</button>
        </div>
      </aside>
      <main className="workspace">
        <header className="workspace-header">
          <Button icon="panel" className="icon-button sidebar-toggle" variant="quiet" aria-controls="fleet" aria-expanded={!fleetHidden} aria-label={fleetHidden ? 'Open machine list' : 'Collapse machine list'} title={fleetHidden ? 'Open machine list' : 'Collapse machine list'} onClick={() => {
            if (expanded) { setExpanded(false); setCollapsed(false); }
            else setCollapsed(!collapsed);
          }} />
          <div className="current-target">
            <h1>{title ?? 'Machines'}</h1>
            {showAddress && <span className="target-address">{machine.address}</span>}
          </div>
          <div className="header-actions">
            {fleet.config?.simulated && <Chip tone="warn">Simulated mode</Chip>}
            {machinePage && machine && indicator && <span className="target-state"><Chip tone={indicator.tone}>{indicator.label}</Chip></span>}
            {machinePage && machine && <PowerMenu key={machine.id} machine={machine} operation={receipt} disabled={Boolean(fleet.problem)} onAction={requestPower} />}
          </div>
        </header>
        {machinePage && <nav className="view-tabs" aria-label="Machine views">
          {views.map((item) => (
            <button type="button" key={item.id} aria-current={activeView === item.id ? 'page' : undefined} onClick={() => { setView(item.id); setExpanded(false); }}>
              <Icon name={item.icon} />{item.label}
            </button>
          ))}
        </nav>}
        <div className={`workspace-content ${machinePage && activeView !== 'details' ? 'console-content' : ''}`}>
          {fleet.config?.simulated === false && fleet.config.transport === 'legacy' && (
            <Notice title="Legacy AMT connections" tone="warn">
              The server connects to every AMT device without encryption and uses Digest authentication. Browser access uses HTTPS and Authentik.
            </Notice>
          )}
          {fleet.problem && <Notice title={fleet.config ? 'Fleet data could not be refreshed' : 'AMTCommander could not load'} tone="danger">
            {fleet.problem}{' '}{fleet.signIn ? <a className="button" href="/">Sign in again</a> : <Button onClick={fleet.config ? () => void fleet.refresh() : fleet.retryBoot}>Try again</Button>}
          </Notice>}
          {feedback && <Notice title={feedback} tone="good"><button type="button" className="notification-close" aria-label="Dismiss message" onClick={() => setFeedback('')}><Icon name="close" /></button></Notice>}
          {machinePage && receipt && <PowerReceipt operation={receipt} refreshFailed={Boolean(power.problems[receipt.id])} />}
          {fleet.config && page === 'profiles' && <Profiles profiles={fleet.profiles} machines={fleet.machines} onSave={(saved) => {
            fleet.acceptProfile(saved);
            setFeedback('Shared login saved');
          }} onRemove={(profile) => {
            fleet.removeProfile(profile);
            setFeedback('Shared login deleted');
          }} />}
          {fleet.config && (page === 'add' || (page === 'edit' && machine)) && (
            <MachineEditor key={page === 'edit' ? machine?.id : 'new'} machine={page === 'edit' ? machine : undefined}
              profiles={fleet.profiles} simulated={fleet.config.simulated} onSave={acceptMachine} onProfileSave={fleet.acceptProfile} onCancel={() => openPage('machine')} />
          )}
          {machinePage && machine && (activeView === 'details' ? (
            <Details key={machine.id} machine={machine} profile={fleet.profiles.find((profile) => profile.id === machine.profileId)}
              historyUrl={grafanaLink(fleet.config?.grafanaUrl, machine.id)} retrying={retrying} retryError={retryState?.problem} onRetry={() => void retryMachine()} onEdit={() => openPage('edit')} onRemove={(removed) => {
                fleet.removeMachine(removed.id);
                setSelected(current => current === removed.id ? undefined : current);
                setView('details');
                setFeedback(`${removed.name} deleted from the fleet`);
              }} />
          ) : (
            <MachineConsole key={`${machine.id}/${activeView}`} machine={machine} mode={activeView}
              stale={Boolean(fleet.problem)} expanded={expanded} onToggleExpanded={() => setExpanded(!expanded)}
              onMachineUpdated={fleet.acceptMachine} onRefresh={fleet.refresh} />
          ))}
          {page === 'machine' && !machine && !fleet.problem && (fleet.loaded ? (
            <section className="empty-fleet" aria-labelledby="empty-heading">
              <span className="empty-fleet-icon"><Icon name="server" /></span>
              <h2 id="empty-heading">Add your first machine</h2>
              <p>Connect an Intel AMT host to manage power and open its remote consoles.</p>
              <Button variant="primary" icon="plus" onClick={() => openPage('add')}>Add machine</Button>
            </section>
          ) : <div className="loading" role="status">Loading fleet…</div>)}
        </div>
      </main>
      {intent && <PowerDialog intent={intent} targetMatches={machine?.id === intent.machineId && machine.name === intent.name && machine.address === intent.address}
        allowed={Boolean(machine && !fleet.problem && supportedActions(machine).includes(intent.action))}
        onClose={() => setIntent(undefined)} onReceipt={(operation) => {
          power.save({ ...operation, machineId: operation.machineId || intent.machineId, targetAddress: operation.targetAddress || intent.address });
          setIntent(undefined);
          void fleet.refresh();
        }} />}
    </div>
  );
}

function MachineConsole({ machine, mode, stale, expanded, onToggleExpanded, onMachineUpdated, onRefresh }: {
  machine: Machine; mode: 'desktop' | 'serial'; stale: boolean; expanded: boolean; onToggleExpanded: () => void;
  onMachineUpdated: (machine: Machine) => void; onRefresh: () => Promise<void>;
}) {
  const [kvmTarget, setKvmTarget] = useState<KvmEnableTarget>();
  const [kvmEnabled, setKvmEnabled] = useState(false);
  const listenerStatus = mode === 'desktop' && !stale ? kvmEnableListenerStatus(machine) : undefined;
  let unavailableReason = stale ? 'Fleet data is unavailable. Reconnect to the server to open a console.' : sessionUnavailable(machine, mode);
  if (listenerStatus) {
    const kvmReason = machine.capabilities?.desktopStatus === 'listener-disabled'
      ? 'The AMT redirection listener is disabled.'
      : 'KVM is disabled in AMT.';
    unavailableReason = machine.power !== 'on' && unavailableReason ? `${unavailableReason} ${kvmReason}` : kvmReason;
  }

  return (
    <>
      {kvmEnabled && <Notice title="KVM enabled" tone="good">
        <button type="button" className="notification-close" aria-label="Dismiss message" onClick={() => setKvmEnabled(false)}><Icon name="close" /></button>
      </Notice>}
      <Suspense fallback={<div role="status" className="console-loading">Loading console…</div>}>
        <ConsoleSession machineId={machine.id} machineName={machine.name} managementAddress={machine.address} mode={mode}
          available={!unavailableReason} unavailableReason={unavailableReason} expanded={expanded} onToggleExpanded={onToggleExpanded}
          unavailableAction={listenerStatus && <Button variant="primary" icon="desktop" onClick={() => {
            setKvmEnabled(false);
            setKvmTarget({ id: machine.id, name: machine.name, address: machine.address, listenerStatus });
          }}>Enable KVM</Button>} />
      </Suspense>
      {kvmTarget && <KvmEnableDialog target={kvmTarget}
        allowed={listenerStatus === kvmTarget.listenerStatus && machine.id === kvmTarget.id &&
          machine.name === kvmTarget.name && machine.address === kvmTarget.address}
        onClose={() => setKvmTarget(undefined)} onEnabled={(updated) => {
          onMachineUpdated(updated);
          setKvmTarget(undefined);
          setKvmEnabled(true);
        }} onRefresh={onRefresh} />}
    </>
  );
}

import { lazy, Suspense, useCallback, useEffect, useRef, useState } from 'react';
import { api, errorMessage, grafanaLink, RequestError, type Config, type Machine, type Operation, type PowerAction, type Profile } from './api';
import { CircleCheck, Clock3, Layers3, LockKeyhole, LockKeyholeOpen, Monitor, PanelLeftClose, PanelsTopLeft, Server, SquareTerminal, UsersRound } from 'lucide-react';
import { Details } from './Details';
import { FleetOverview, formatIndex, machineLink, machineVerification } from './FleetOverview';
import { HardwareArt } from './HardwareArt';
import { KvmEnableDialog, type KvmEnableTarget } from './KvmEnable';
import { MachineEditor } from './MachineEditor';
import { PowerDialog, PowerMenu, PowerReceipt, operationActive, operationNeedsObservation, type PowerIntent } from './Power';
import { kvmEnableListenerStatus, machineIndicator, sessionUnavailable, supportedActions } from './presentation';
import { Profiles } from './Profiles';
import { Button, Icon, Notice } from './ui';

const ConsoleSession = lazy(async () => {
  const module = await import('./session/ConsoleSession');
  return { default: module.ConsoleSession };
});

type View = 'desktop' | 'serial' | 'details';
type Page = 'fleet' | 'machine' | 'add' | 'edit' | 'profiles';
type Route = { page: Page; id?: string; view?: View };
const viewIcons = { desktop: Monitor, serial: SquareTerminal, details: Server };
const views: Array<{ id: View; label: string }> = [
  { id: 'desktop', label: 'Desktop' }, { id: 'serial', label: 'Serial' }, { id: 'details', label: 'Details' },
];
function currentRoute(): Route {
  const [, section, rawId, part] = window.location.hash.slice(1).split('/');
  if (section === 'logins') return { page: 'profiles' };
  if (section === 'enroll') return { page: 'add' };
  if (section === 'machines' && rawId) {
    try {
      const id = decodeURIComponent(rawId);
      if (part === 'edit') return { page: 'edit', id };
      return { page: 'machine', id, view: views.find(v => v.id === part)?.id };
    } catch { /* Fall back to the fleet for malformed links. */ }
  }
  return { page: 'fleet' };
}
function useWorkspaceRoute() {
  const [route, setRoute] = useState<Route>(currentRoute);
  useEffect(() => {
    const read = () => setRoute(currentRoute());
    window.addEventListener('popstate', read);
    window.addEventListener('hashchange', read);
    return () => { window.removeEventListener('popstate', read); window.removeEventListener('hashchange', read); };
  }, []);
  function navigate(hash: string) {
    if (window.location.hash !== hash) window.history.pushState(null, '', hash);
    setRoute(currentRoute());
  }
  return [route, navigate] as const;
}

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
  const [route, navigate] = useWorkspaceRoute();
  const page = route.page;
  const narrowScreen = '(max-width: 760px)';
  const [collapsed, setCollapsed] = useState(() => window.matchMedia(narrowScreen).matches);
  const [expanded, setExpanded] = useState(false);
  const [intent, setIntent] = useState<PowerIntent>();
  const [retry, setRetry] = useState<Record<string, { before?: string | null; until: number; problem?: string }>>({});
  const [feedback, setFeedback] = useState('');
  const firstHeading = useRef<HTMLHeadingElement>(null);
  const reopen = useRef<HTMLButtonElement>(null);
  const closeRail = useRef<HTMLButtonElement>(null);
  const previousPage = useRef(page + '/' + (route.id ?? ''));
  const machine = fleet.machines.find(item => item.id === route.id);
  const machinePage = page === 'machine' && Boolean(machine);
  const activeView = route.view ?? (machine?.status === 'verified' ? 'desktop' : 'details');
  const fleetHidden = expanded || collapsed;
  const receipt = machine && power.receipts[machine.id];
  const retryState = machine && retry[machine.id];
  const retryingIds = new Set(fleet.machines.filter(item => {
    const state = retry[item.id];
    return state && !state.problem && item.lastAttemptAt === state.before && state.until > Date.now();
  }).map(item => item.id));
  const retryError = fleet.machines.filter(item => item.status === 'pending' && retry[item.id]?.problem)
    .map(item => item.name + ' — ' + retry[item.id].problem).join(' ');
  const model = [machine?.inventory?.manufacturer, machine?.inventory?.model].filter(Boolean).join(' ');
  const title = page === 'fleet' ? 'Fleet overview' : page === 'profiles' ? 'Shared logins' : page === 'edit' ? 'Edit machine' : page === 'add' ? 'Add machine' : machine?.name ?? 'Machine';
  const index = formatIndex(fleet.machines.findIndex(item => item.id === route.id));
  const indicator = machine ? (fleet.problem ? { label: 'Unverified', tone: 'neutral' } : machineIndicator(machine)) : undefined;
  const fleetCounts = fleet.machines.reduce((counts, item) => {
    const state = machineVerification(item).label;
    if (state === 'Verified') counts.verified++;
    else if (state === 'Pending') counts.pending++;
    else counts.attention++;
    return counts;
  }, { verified: 0, pending: 0, attention: 0 });

  useEffect(() => {
    const query = window.matchMedia(narrowScreen);
    const resized = () => setCollapsed(query.matches);
    query.addEventListener('change', resized);
    return () => query.removeEventListener('change', resized);
  }, []);
  useEffect(() => {
    const target = page + '/' + (route.id ?? '');
    if (target !== previousPage.current) {
      setExpanded(false);
      if (window.matchMedia(narrowScreen).matches) setCollapsed(true);
      firstHeading.current?.focus({ preventScroll: true });
      window.scrollTo(0, 0);
    }
    previousPage.current = target;
  }, [page, route.id]);

  function toggleRail(show: boolean) {
    setExpanded(false);
    setCollapsed(!show);
    window.requestAnimationFrame(() => (show ? closeRail : reopen).current?.focus({ preventScroll: true }));
  }
  function move(hash: string) {
    setExpanded(false);
    setFeedback('');
    if (window.matchMedia(narrowScreen).matches) setCollapsed(true);
    navigate(hash);
  }
  function openPage(next: Page) {
    if (next === 'machine' && machine) move(machineLink(machine));
    else if (next === 'edit' && machine) move('#/machines/' + encodeURIComponent(machine.id) + '/edit');
    else move(next === 'add' ? '#/enroll' : next === 'profiles' ? '#/logins' : '#/fleet');
  }
  function chooseMachine(item: Machine, nextView?: View) {
    move(machineLink(item, nextView));
  }
  function setView(next: View) {
    if (machine) chooseMachine(machine, next);
  }
  function acceptMachine(saved: Machine) {
    fleet.acceptMachine(saved);
    chooseMachine(saved, 'details');
    setFeedback(page === 'edit' ? 'Machine updated' : 'Machine saved');
  }

  async function retryMachine(item: Machine) {
    const id = item.id;
    if (retryingIds.has(id)) return;
    const before = item.lastAttemptAt;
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
      <a className="skip-link" href="#workspace" onClick={event => { event.preventDefault(); firstHeading.current?.focus(); }}>Skip to workspace</a>
      <aside className="sidebar" id="fleet" aria-label="Fleet" hidden={fleetHidden}>
        <div className="brand">
          <button type="button" className="brand-home" aria-label="AMTCommander home" onClick={() => openPage('fleet')}>
            <svg viewBox="0 0 32 34" aria-hidden="true" className="brand-emblem"><path fill="currentColor" d="M1 12 24 1l7 4L8 16zm0 8 23-11 7 4L8 24zm0 8 23-11 7 4L8 32z"/></svg>
            <span>AMTCommander</span>
          </button>
          <button type="button" ref={closeRail} className="rail-toggle" aria-controls="fleet" aria-expanded="true" aria-label="Collapse machine list" title="Collapse machine list" onClick={() => toggleRail(false)}><PanelLeftClose size={17} aria-hidden="true" /></button>
        </div>
        <nav className="workspace-nav" aria-label="Workspace">
          <button type="button" className="rail-link" aria-current={page === 'fleet' ? 'page' : undefined} data-section={page === 'add' || undefined} onClick={() => openPage('fleet')}><PanelsTopLeft strokeWidth={1.65} aria-hidden="true" />Fleet</button>
          <button type="button" className="rail-link fleet-library" aria-current={page === 'profiles' ? 'page' : undefined} aria-description="AMT logins shared with the fleet" disabled={!fleet.config} onClick={() => openPage('profiles')}><Icon name="key" />Shared logins</button>
        </nav>
        <div className="fleet-content">
          <div className="fleet-heading">
            <h2>Machines</h2>
            <div className="fleet-heading-tools">
              {page !== 'fleet' && page !== 'add' && <Button icon="plus" variant="quiet" className="icon-button" aria-label="Add machine" title="Add machine" disabled={!fleet.config} onClick={() => openPage('add')} />}
              {fleet.loaded && <span className="fleet-count">
                <span aria-hidden="true">{String(fleet.machines.length).padStart(2, '0')}</span>
                <span className="sr-only">{fleet.machines.length} {fleet.machines.length === 1 ? 'machine' : 'machines'} in fleet</span>
              </span>}
            </div>
          </div>
          {!fleet.machines.length && <p className="fleet-empty">{fleet.loaded ? 'No machines yet' : fleet.problem ? 'Fleet unavailable' : 'Loading fleet…'}</p>}
          <ul className="fleet-list">
            {fleet.machines.map(item => {
              const verification = machineVerification(item, Boolean(fleet.problem));
              const status = verification.tone === 'good' ? machineIndicator(item) : verification;
              return <li key={item.id}>
                <button type="button" className="fleet-machine" aria-label={item.name} aria-description={status.label}
                  title={[item.name, item.address, status.label].join(' · ')}
                  aria-current={route.id === item.id && (page === 'machine' || page === 'edit') ? 'page' : undefined} onClick={() => chooseMachine(item)}>
                  <span className="device-glyph" aria-hidden="true" /><strong>{item.name}</strong>
                  <span className={'machine-lamp lamp-' + status.tone} aria-hidden="true" />
                </button>
              </li>;
            })}
          </ul>
        </div>
        <div className="fleet-footer"><UsersRound size={18} strokeWidth={1.6} aria-hidden="true" /><span>Fleet operators</span></div>
      </aside>
      <main className={'workspace page-' + page} id="workspace">
        <header className={'workspace-header hero-' + (page === 'machine' ? 'machine' : page === 'fleet' ? 'fleet' : 'secondary')}>
          <div className="hero-art" aria-hidden="true"><HardwareArt variant={page === 'fleet' ? 'fleet' : page === 'add' || page === 'edit' ? 'enroll' : 'machine'} /></div>
          <div className="hero-info">
            <div className="hero-eyebrow">{fleetHidden && <button type="button" ref={reopen} className="reopen-fleet" aria-controls="fleet" aria-expanded="false" aria-label="Open machine list" title="Open machine list" onClick={() => toggleRail(true)}><Icon name="panel" /></button>}
              {page === 'fleet' || page === 'profiles' ? <span>Workspace</span> : <>
                <button type="button" className="hero-crumb" onClick={() => openPage('fleet')}>Fleet</button>
                <span aria-hidden="true">/</span>
                <span>{page === 'machine' ? 'Machine ' + (machine ? index : '—') : page === 'edit' ? 'Edit machine' : 'Enrollment'}</span>
              </>}
            </div>
            <div className="hero-title">
              <h1 ref={firstHeading} tabIndex={-1}>{title}</h1>
              {machinePage && indicator && <span className={'hero-indicator flag-' + indicator.tone}>{indicator.label}</span>}
            </div>
            {page === 'fleet' && <div className="fleet-summary">{fleet.loaded && !fleet.problem ? <>
              <span>{fleet.machines.length} {fleet.machines.length === 1 ? 'machine' : 'machines'}</span>
              <span className="verified"><CircleCheck size={16} aria-hidden="true" />{fleetCounts.verified} verified</span>
              <span className="pending"><Clock3 size={16} aria-hidden="true" />{fleetCounts.pending} pending</span>
              {fleetCounts.attention > 0 && <span>{fleetCounts.attention} to review</span>}
            </> : fleet.problem ? 'Fleet status unavailable' : 'Reading inventory…'}</div>}
            {machinePage && machine && <>
              <div className="machine-header-line">
                <code className="target-address">{machine.address}</code>
                {model && <span className="machine-model">{model}</span>}
              </div>
              <div className="header-actions">
                <PowerMenu key={machine.id} machine={machine} operation={receipt} disabled={Boolean(fleet.problem)} onAction={requestPower} />
              </div>
            </>}
            {page === 'profiles' && <p className="hero-subtitle">AMT credentials for the shared fleet.</p>}
          </div>
        </header>
        {machinePage && <nav className="view-tabs" aria-label="Machine views">
          {views.map(item => {
            const ViewIcon = viewIcons[item.id];
            return <button type="button" key={item.id} aria-current={activeView === item.id ? 'page' : undefined} onClick={() => setView(item.id)}>
              <ViewIcon size={17} aria-hidden="true" />{item.label}
            </button>;
          })}
        </nav>}
        <div className={`workspace-content ${machinePage && activeView !== 'details' ? 'console-content' : ''}`}>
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
              profiles={fleet.profiles} simulated={fleet.config.simulated} onSave={acceptMachine} onProfileSave={fleet.acceptProfile} onCancel={() => { if (page === 'edit' && machine) chooseMachine(machine, 'details'); else openPage('fleet'); }} />
          )}
          {machinePage && machine && (activeView === 'details' ? (
            <Details key={machine.id} machine={machine} profile={fleet.profiles.find((profile) => profile.id === machine.profileId)}
              historyUrl={grafanaLink(fleet.config?.grafanaUrl, machine.id)} retrying={retryingIds.has(machine.id)} retryError={retryState?.problem} onRetry={() => void retryMachine(machine)} onEdit={() => openPage('edit')} onRemove={(removed) => {
                fleet.removeMachine(removed.id);
                openPage('fleet');
                setFeedback(`${removed.name} deleted from the fleet`);
              }} />
          ) : (
            <MachineConsole key={`${machine.id}/${activeView}`} machine={machine} mode={activeView}
              stale={Boolean(fleet.problem)} expanded={expanded} onToggleExpanded={() => setExpanded(!expanded)}
              onMachineUpdated={fleet.acceptMachine} onRefresh={fleet.refresh} onReviewDetails={() => setView('details')} />
          ))}
          {page === 'fleet' && <FleetOverview machines={fleet.machines} loaded={fleet.loaded} problem={Boolean(fleet.problem)} allowAdd={Boolean(fleet.config) && !fleet.problem}
            retryMachine={retryMachine} retryingIds={retryingIds} retryError={retryError} chooseMachine={chooseMachine} addMachine={() => openPage('add')} />}
          {(page === 'machine' || page === 'edit') && !machine && !fleet.problem && (fleet.loaded ? <Notice title="Machine is no longer in this fleet" tone="warn"><Button onClick={() => openPage('fleet')}>Return to Fleet</Button></Notice> : <div className="loading" role="status">Loading machine…</div>)}
        </div>
        {fleet.config && <footer className="workspace-footer">
          {fleet.config.simulated ? <div className="transport-status"><Layers3 aria-hidden="true" /><strong>Simulated mode</strong><p>No physical devices are connected.</p></div>
            : fleet.config.transport === 'legacy' ? <div className="transport-status transport-legacy" role="status">
              <LockKeyholeOpen aria-hidden="true" /><strong>Legacy AMT<span className="sr-only"> connections</span></strong><p>Device traffic is unencrypted.</p>
              <details><summary aria-label="About legacy AMT connections">Details</summary><p>The server connects to every AMT device without encryption and uses Digest authentication. Browser access uses HTTPS and Authentik.</p></details>
            </div> : <div className="transport-status"><LockKeyhole aria-hidden="true" /><strong>AMT over TLS</strong><p>Device certificates are verified.</p></div>}
        </footer>}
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

function MachineConsole({ machine, mode, stale, expanded, onToggleExpanded, onMachineUpdated, onRefresh, onReviewDetails }: {
  machine: Machine; mode: 'desktop' | 'serial'; stale: boolean; expanded: boolean; onToggleExpanded: () => void;
  onMachineUpdated: (machine: Machine) => void; onRefresh: () => Promise<void>; onReviewDetails: () => void;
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
        <ConsoleSession machine={machine} stale={stale} onReviewDetails={onReviewDetails} machineId={machine.id} machineName={machine.name} managementAddress={machine.address} mode={mode}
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

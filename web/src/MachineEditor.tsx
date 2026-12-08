import { useState, type FormEvent } from 'react';
import { ArrowRight, ChevronDown, CircleCheck, KeyRound, ShieldAlert, Wifi, WifiOff } from 'lucide-react';
import { api, errorMessage, type Machine, type MachineCheck, type Profile } from './api';
import { checkCopy, consoleSetting, powerLabel } from './presentation';
import { ProfileDialog } from './Profiles';
import { Button, Chip, Facts, Notice } from './ui';
import './interiors.css';

interface MachineEditorProps {
  machine?: Machine;
  profiles: Profile[];
  simulated: boolean;
  onSave: (machine: Machine) => void;
  onProfileSave: (profile: Profile) => void;
  onCancel: () => void;
}

export function MachineEditor({ machine, profiles, simulated, onSave, onProfileSave, onCancel }: MachineEditorProps) {
  const [address, setAddress] = useState(machine?.address ?? '');
  const [name, setName] = useState(machine?.name ?? '');
  const [source, setSource] = useState<'shared' | 'local'>(machine && !machine.profileId ? 'local' : 'shared');
  const [profileId, setProfileId] = useState(machine?.profileId ?? profiles[0]?.id ?? '');
  const [username, setUsername] = useState('');
  const [password, setPassword] = useState('');
  const [check, setCheck] = useState<MachineCheck>();
  const [profileDialog, setProfileDialog] = useState(false);
  const [activity, setActivity] = useState<'checking' | 'saving'>();
  const [problem, setProblem] = useState('');
  const busy = Boolean(activity);
  const retainsLocal = Boolean(machine && !machine.profileId && source === 'local');
  const canRetainLocal = retainsLocal && !username && !password;
  const profile = profiles.find((item) => item.id === profileId);
  const savedBinding = machine?.profileId ? profiles.find((item) => item.id === machine.profileId) : undefined;
  const sameBinding = source === 'shared' ? profileId === machine?.profileId : canRetainLocal;
  const canRename = Boolean(machine && name.trim() && name.trim() !== machine.name && address.trim() === machine.address && sameBinding);
  const canCheck = Boolean(address.trim() && (source === 'shared' ? profile : canRetainLocal || (username.trim() && password)));
  const canSave = Boolean(check?.checkId && (check.result === 'success' || check.result === 'unreachable'));
  const outcome = check ? checkCopy[check.result] : undefined;

  function invalidate() {
    setCheck(undefined);
    setProblem('');
  }

  async function testConnection(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (busy || !canCheck) return;
    invalidate();
    setActivity('checking');
    try {
      const draft = { machineId: machine?.id, address: address.trim(), name: name.trim() };
      const binding = source === 'shared' ? { profileId } : canRetainLocal ? {} : { username: username.trim(), password };
      const result = await api.check({ ...draft, ...binding });
      setCheck(result);
    } catch (error) {
      setProblem(errorMessage(error));
    } finally {
      setActivity(undefined);
    }
  }

  async function save(rename: boolean) {
    if (busy) return;
    setActivity('saving');
    setProblem('');
    try {
      if (rename && machine && canRename) {
        onSave(await api.renameMachine(machine.id, name.trim()));
      } else if (check && canSave) {
        onSave(await api.saveMachine(check.checkId, machine?.id));
      }
    } catch (error) {
      setProblem(errorMessage(error));
    } finally {
      setActivity(undefined);
    }
  }

  function chooseSource(next: 'shared' | 'local') {
    if (next === source) return;
    setSource(next);
    setUsername('');
    setPassword('');
    if (next === 'shared' && !profile) setProfileId(profiles[0]?.id ?? '');
    invalidate();
  }

  const unreachable = check?.result === 'unreachable';
  const SummaryIcon = unreachable ? WifiOff : check?.result === 'success' ? CircleCheck : check || problem ? ShieldAlert : Wifi;
  const panelTitle = activity === 'checking' ? 'Checking AMT connection…' : activity === 'saving' ? 'Saving machine…' : unreachable ? 'Host unreachable' : outcome?.title ?? 'Test your connection';
  const panelSummary = unreachable
    ? `Save ${name.trim() || address.trim()} as pending. The server will retry automatically.`
    : outcome?.detail ?? 'Verify the address and AMT login before saving the machine.';

  return (
    <section className="machine-editor" aria-label={machine ? 'Edit machine settings' : 'Enroll a machine'}>
      <form className="machine-editor-form" onSubmit={testConnection} autoComplete="off">
        <fieldset className="machine-editor-grid" disabled={busy}>
          <div className="machine-editor-fields">
            <section className="enrollment-step" aria-labelledby="machine-identity-heading">
              <h2 id="machine-identity-heading"><span aria-hidden="true">01</span>Machine identity</h2>
              <label>Display name <span className="optional">(optional)</span>
                <input value={name} placeholder="Defaults to management address" onChange={(event) => { setName(event.target.value); invalidate(); }} maxLength={80} />
              </label>
              <label>AMT hostname or IP
                <input value={address} className="mono" placeholder={simulated ? 'node-01.example.test' : 'Hostname or IP'} onChange={(event) => { setAddress(event.target.value); invalidate(); }} autoCapitalize="none" spellCheck={false} maxLength={253} required />
              </label>
              {simulated && !machine && <p className="field-help">Simulator addresses: <code>node-01.example.test</code> for a reachable host or <code>offline.example.test</code> for a pending host.</p>}
            </section>
            <section className="enrollment-step enrollment-login" aria-labelledby="machine-login-heading">
              <div className="enrollment-step-heading">
                <h2 id="machine-login-heading"><span aria-hidden="true">02</span>AMT login</h2>
                {machine && <Chip>{machine.profileId ? `Shared · ${savedBinding?.name ?? 'Saved login'}` : 'This machine only'}</Chip>}
              </div>
              <div className="enrollment-source" role="group" aria-label="Credential source">
                <Button aria-pressed={source === 'shared'} onClick={() => chooseSource('shared')}>{machine && !machine.profileId ? 'Switch to shared login' : 'Shared login'}</Button>
                <Button aria-pressed={source === 'local'} onClick={() => chooseSource('local')}>{machine?.profileId ? 'Use machine-specific login' : 'This machine only'}</Button>
              </div>
              {source === 'shared' ? (
                <div className="enrollment-shared">
                  {profiles.length > 0 ? <label>
                    <span className="editor-select-label">Saved login</span>
                    <span className="enrollment-select">
                      <KeyRound aria-hidden="true" />
                      <select value={profileId} onChange={(event) => { setProfileId(event.target.value); invalidate(); }}>
                        <option value="" disabled>Select shared login</option>
                        {profiles.map((item) => <option key={item.id} value={item.id}>{item.name}</option>)}
                      </select>
                      <ChevronDown aria-hidden="true" />
                    </span>
                  </label> : <p className="field-help">Create a shared login to use it across your fleet.</p>}
                  <Button variant="quiet" icon="plus" onClick={() => setProfileDialog(true)}>New shared login</Button>
                </div>
              ) : (
                <>
                  <div className="field-pair">
                    <label>AMT username<input autoComplete="off" value={username} onChange={(event) => { setUsername(event.target.value); invalidate(); }} required={!canRetainLocal} /></label>
                    <label>AMT password<input type="password" autoComplete="new-password" value={password} onChange={(event) => { setPassword(event.target.value); invalidate(); }} required={!canRetainLocal} /></label>
                  </div>
                  <p className="field-help">{retainsLocal ? 'Leave both fields blank to keep the saved machine login.' : 'These credentials apply only to this machine.'}</p>
                </>
              )}
            </section>
            <div className="enrollment-cancel">
              <Button variant="quiet" onClick={onCancel}>Cancel</Button>
              {canRename && !check && <Button onClick={() => void save(true)}>Save display name</Button>}
            </div>
          </div>
          <section className={`connection-test${outcome ? ` connection-test-${outcome.tone}` : ''}`} aria-label="Connection test">
            <p className="connection-test-label">Connection test</p>
            <div className="connection-test-result" role="status">
              <SummaryIcon className="connection-test-icon" aria-hidden="true" strokeWidth={1.3} />
              <h2>{panelTitle}</h2>
              {!busy && <p>{panelSummary}</p>}
              {check?.result === 'success' && !busy && <Facts rows={[
                ['Reported power', powerLabel(check.power)],
                ['Remote Desktop', consoleSetting(check.capabilities, 'desktop').label],
                ['Serial-over-LAN', consoleSetting(check.capabilities, 'serial').label],
              ]} />}
            </div>
            {problem && <Notice title="Machine change could not be completed" tone="danger">{problem}</Notice>}
            <div className="connection-test-actions">
              {canSave && <Button variant="primary" onClick={() => void save(false)}>{unreachable ? 'Save as pending' : machine ? 'Save changes' : 'Save machine'}</Button>}
              <Button className={canSave ? 'connection-test-again' : ''} type="submit" variant={canSave ? 'quiet' : 'primary'} disabled={!canCheck}>
                {busy ? 'Working…' : check ? 'Test again' : 'Test connection'}
                {!canSave && <ArrowRight aria-hidden="true" />}
              </Button>
            </div>
          </section>
        </fieldset>
      </form>
      {profileDialog && <ProfileDialog onClose={() => setProfileDialog(false)} onSave={(created) => {
        onProfileSave(created);
        setProfileId(created.id);
        setProfileDialog(false);
        invalidate();
      }} />}
    </section>
  );
}

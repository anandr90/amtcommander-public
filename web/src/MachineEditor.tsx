import { useState, type FormEvent } from 'react';
import { api, errorMessage, type Machine, type MachineCheck, type Profile } from './api';
import { checkCopy, consoleSetting, powerLabel } from './presentation';
import { ProfileDialog } from './Profiles';
import { Button, Chip, Facts, Icon, Notice } from './ui';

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
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState('');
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
    setBusy(true);
    try {
      const draft = { machineId: machine?.id, address: address.trim(), name: name.trim() };
      const binding = source === 'shared' ? { profileId } : canRetainLocal ? {} : { username: username.trim(), password };
      const result = await api.check({ ...draft, ...binding });
      setCheck(result);
    } catch (error) {
      setProblem(errorMessage(error));
    } finally {
      setBusy(false);
    }
  }

  async function save(rename: boolean) {
    if (busy) return;
    setBusy(true);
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
      setBusy(false);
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

  return (
    <section className="content-card editor-card" aria-labelledby="machine-editor-title">
      <header className="section-heading">
        <span className="section-icon"><Icon name={machine ? 'edit' : 'server'} /></span>
        <div>
          <h2 id="machine-editor-title">{machine ? 'Edit machine' : 'Add machine'}</h2>
          <p>Enter the Intel AMT management hostname or IP for an already provisioned machine.</p>
        </div>
      </header>
      <form className="editor-form" onSubmit={testConnection} autoComplete="off">
        <fieldset disabled={busy}>
          <div className="field-pair">
            <label>AMT hostname or IP
              <input value={address} className="mono" placeholder={simulated ? 'node-01.example.test' : 'Hostname or IP'} onChange={(event) => { setAddress(event.target.value); invalidate(); }} autoCapitalize="none" spellCheck={false} maxLength={253} required />
            </label>
            <label>Display name <span className="optional">(optional)</span>
              <input value={name} placeholder="Defaults to management address" onChange={(event) => { setName(event.target.value); invalidate(); }} maxLength={80} />
            </label>
          </div>
          {simulated && !machine && <p className="field-help">Simulator addresses: <code>node-01.example.test</code> for a reachable host or <code>offline.example.test</code> for a pending host.</p>}
          <div className="form-section">
            <div className="form-section-header">
              <h3>AMT login</h3>
              {machine && <Chip>{machine.profileId ? `Shared · ${savedBinding?.name ?? 'Saved login'}` : 'This machine only'}</Chip>}
            </div>
            <div className="segmented" role="group" aria-label="Credential source">
              <Button aria-pressed={source === 'shared'} onClick={() => chooseSource('shared')}>{machine && !machine.profileId ? 'Switch to shared login' : 'Shared login'}</Button>
              <Button aria-pressed={source === 'local'} onClick={() => chooseSource('local')}>{machine?.profileId ? 'Use machine-specific login' : 'This machine only'}</Button>
            </div>
            {source === 'shared' ? (
              <div className="login-source">
                {profiles.length > 0 ? <label>Saved login
                  <select value={profileId} onChange={(event) => { setProfileId(event.target.value); invalidate(); }}>
                    <option value="" disabled>Select shared login</option>
                    {profiles.map((item) => <option key={item.id} value={item.id}>{item.name}</option>)}
                  </select>
                </label> : <p className="field-help">Create a shared login to use it across your fleet.</p>}
                <Button icon="plus" onClick={() => setProfileDialog(true)}>New shared login</Button>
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
          </div>
          {check && outcome && <Notice title={outcome.title} tone={outcome.tone}>
            {outcome.detail}
            {check.result === 'success' && <Facts rows={[
              ['Reported power', powerLabel(check.power)],
              ['Remote Desktop', consoleSetting(check.capabilities, 'desktop').label],
              ['Serial-over-LAN', consoleSetting(check.capabilities, 'serial').label],
            ]} />}
          </Notice>}
          {problem && <Notice title="Machine change could not be completed" tone="danger">{problem}</Notice>}
          <div className="actions">
            <Button onClick={onCancel}>Cancel</Button>
            {canRename && !check && <Button onClick={() => void save(true)}>Save display name</Button>}
            <Button type="submit" variant={canSave ? undefined : 'primary'} disabled={!canCheck} icon="refresh">{busy ? 'Working…' : check ? 'Test again' : 'Test connection'}</Button>
            {canSave && <Button variant="primary" icon="check" onClick={() => void save(false)}>{check?.result === 'unreachable' ? 'Save as pending' : machine ? 'Save changes' : 'Save machine'}</Button>}
          </div>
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

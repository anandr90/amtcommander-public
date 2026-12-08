import { useState, type FormEvent } from 'react';
import { api, errorMessage, type Machine, type Profile } from './api';
import { Button, Chip, Dialog, Facts, Icon, Notice } from './ui';

export function ProfileDialog({ profile, onClose, onSave }: {
  profile?: Profile; onClose: () => void; onSave: (profile: Profile) => void;
}) {
  const [name, setName] = useState(profile?.name ?? '');
  const [username, setUsername] = useState(profile?.username ?? '');
  const [password, setPassword] = useState('');
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState('');

  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (busy || !name.trim() || !username.trim() || !password) return;
    setBusy(true);
    setProblem('');
    const body = { name: name.trim(), username: username.trim(), password };
    try {
      const saved = profile ? await api.updateProfile(profile.id, body) : await api.createProfile(body);
      onSave(saved);
    } catch (error) {
      setProblem(errorMessage(error));
    } finally {
      setBusy(false);
    }
  }

  return (
    <Dialog title={profile ? 'Replace saved login' : 'New shared login'} onClose={onClose} closeDisabled={busy}>
      <form className="profile-form" onSubmit={save} autoComplete="off">
        <fieldset disabled={busy}>
          {profile && <Notice title={`${profile.machineCount} ${profile.machineCount === 1 ? 'machine uses' : 'machines use'} this login`} tone="warn">
            AMTCommander will reverify these machines using the replacement. Device passwords are managed separately.
          </Notice>}
          <label>Shared login name<input value={name} onChange={(event) => setName(event.target.value)} required maxLength={60} /></label>
          <label>AMT username<input value={username} onChange={(event) => setUsername(event.target.value)} required autoComplete="off" /></label>
          <label>{profile ? 'Replacement AMT password' : 'AMT password'}<input type="password" value={password} onChange={(event) => setPassword(event.target.value)} required autoComplete="new-password" /></label>
          {problem && <Notice title="Login could not be saved" tone="danger">{problem}</Notice>}
          <div className="actions">
            <Button onClick={onClose}>Cancel</Button>
            <Button icon="key" type="submit" variant="primary" disabled={!name.trim() || !username.trim() || !password}>{busy ? 'Saving…' : profile ? 'Replace saved login' : 'Save shared login'}</Button>
          </div>
        </fieldset>
      </form>
    </Dialog>
  );
}

function RemoveProfileDialog({ profile, onClose, onRemove }: { profile: Profile; onClose: () => void; onRemove: () => void }) {
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState('');

  async function remove() {
    setBusy(true);
    setProblem('');
    try {
      await api.removeProfile(profile.id);
      onRemove();
    } catch (error) {
      setProblem(errorMessage(error));
    } finally {
      setBusy(false);
    }
  }

  return (
    <Dialog title="Delete shared login" onClose={onClose} closeDisabled={busy}>
      <p>Delete <strong>{profile.name}</strong> from the AMT login library?</p>
      {problem && <Notice title="Login could not be deleted" tone="danger">{problem}</Notice>}
      <div className="actions">
        <Button autoFocus onClick={onClose} disabled={busy}>Cancel</Button>
        <Button variant="danger" onClick={() => void remove()} disabled={busy}>{busy ? 'Deleting…' : 'Delete login'}</Button>
      </div>
    </Dialog>
  );
}

export function Profiles({ profiles, machines, onSave, onRemove }: {
  profiles: Profile[]; machines: Machine[]; onSave: (profile: Profile) => void; onRemove: (profile: Profile) => void;
}) {
  const [editing, setEditing] = useState<'new' | Profile>();
  const [deleting, setDeleting] = useState<Profile>();

  return (
    <section className="profiles-library" aria-labelledby="profiles-title">
      <header className="library-heading">
        <h2 id="profiles-title">Saved credentials</h2>
        <Button variant="primary" icon="plus" onClick={() => setEditing('new')}>New shared login</Button>
      </header>
      {profiles.length === 0 && <div className="empty-library">
        <Icon name="key" />
        <h3>No shared logins yet</h3>
        <p>Save an AMT login to reuse it when enrolling machines.</p>
      </div>}
      <ul className="profile-list">
        {profiles.map((profile) => {
          const machineNames = machines.filter((machine) => machine.profileId === profile.id).map((machine) => machine.name);
          return (
            <li key={profile.id} className="profile library-profile">
              <div className="library-profile-data">
                <div className="profile-header">
                  <span className="library-profile-icon"><Icon name="key" /></span>
                  <h3>{profile.name}</h3>
                  <Chip>{profile.machineCount} {profile.machineCount === 1 ? 'machine' : 'machines'}</Chip>
                  {profile.paused && <Chip tone="warn">Verification paused</Chip>}
                </div>
                <Facts rows={[
                  ['AMT username', <code>{profile.username}</code>],
                  ['Used by', machineNames.length > 0 ? machineNames.join(', ') : profile.machineCount > 0 ? `${profile.machineCount} machines` : 'No machines'],
                ]} />
              </div>
              <div className="actions profile-actions">
                {profile.machineCount === 0 && <Button variant="quiet" onClick={() => setDeleting(profile)}>Delete login</Button>}
                <Button icon="key" onClick={() => setEditing(profile)}>Replace saved login</Button>
              </div>
            </li>
          );
        })}
      </ul>
      {editing && <ProfileDialog profile={editing === 'new' ? undefined : profiles.find((item) => item.id === editing.id) ?? editing} onClose={() => setEditing(undefined)} onSave={(saved) => { onSave(saved); setEditing(undefined); }} />}
      {deleting && <RemoveProfileDialog profile={deleting} onClose={() => setDeleting(undefined)} onRemove={() => { onRemove(deleting); setDeleting(undefined); }} />}
    </section>
  );
}

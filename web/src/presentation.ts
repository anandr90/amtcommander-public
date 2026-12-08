import type { Capabilities, CheckResult, Machine, PowerAction, PowerState } from './api';
import type { Tone } from './ui';

export const actionLabels: Record<PowerAction, string> = {
  on: 'Power on',
  off: 'Power off',
  restart: 'Restart',
};

export const checkCopy: Record<CheckResult, { title: string; detail: string; tone: Tone }> = {
  success: { title: 'AMT connection verified', detail: 'The management interface accepted the login.', tone: 'good' },
  unreachable: { title: 'AMT unreachable', detail: 'The management interface did not respond. You can save this machine as pending.', tone: 'warn' },
  auth: { title: 'Login rejected', detail: 'Check the AMT username and password or choose a different saved login.', tone: 'danger' },
  trust: { title: 'Certificate check failed', detail: 'Check that the address matches the AMT certificate and that its issuer is trusted by the server.', tone: 'danger' },
  identity: { title: 'Machine identity conflict', detail: 'Confirm the management address and expected device before trying again.', tone: 'danger' },
  unknown: { title: 'Connection unverified', detail: 'Check the management address and try again.', tone: 'warn' },
};

export function powerLabel(power: PowerState | undefined): string {
  if (power === 'on') return 'On';
  if (power === 'off') return 'Off';
  if (power === 'sleep') return 'Sleep';
  return 'Unknown';
}

export function machineIndicator(machine: Machine): { label: string; tone: Tone } {
  if (machine.status === 'pending') return { label: 'Pending verification', tone: 'warn' };
  if (machine.profilePaused) return { label: 'Shared login paused', tone: 'warn' };
  if (machine.lastResult !== 'success') return { label: checkCopy[machine.lastResult]?.title ?? 'Needs attention', tone: machine.lastResult === 'unreachable' ? 'warn' : 'danger' };
  if (machine.power === 'on') return { label: 'Power on', tone: 'good' };
  if (machine.power === 'off') return { label: 'Power off', tone: 'neutral' };
  if (machine.power === 'sleep') return { label: 'Sleep', tone: 'neutral' };
  return { label: 'Power unknown', tone: 'warn' };
}

export function supportedActions(machine: Machine): PowerAction[] {
  if (machine.status !== 'verified' || machine.lastResult !== 'success' || machine.power === 'unknown' || machine.profilePaused) return [];
  const available: PowerAction[] = machine.power === 'on' ? ['restart', 'off'] : ['on'];
  return machine.powerActions ? available.filter((action) => machine.powerActions?.includes(action)) : available;
}

export function consoleSetting(capabilities: Capabilities | null | undefined, mode: 'desktop' | 'serial') {
  const name = mode === 'desktop' ? 'KVM' : 'Serial-over-LAN';
  if (capabilities?.[mode]) return { label: 'Enabled', reason: undefined };
  const status = capabilities?.[mode === 'desktop' ? 'desktopStatus' : 'serialStatus'];
  switch (status) {
    case 'disabled-in-mebx':
      return { label: 'Disabled in MEBx', reason: 'KVM is disabled in Intel MEBx. Enable KVM in the machine’s local firmware settings, then use Retry now in Details.' };
    case 'disabled':
      return { label: 'Disabled in AMT', reason: `${name} is disabled in AMT. Check the machine’s redirection settings, then use Retry now in Details.` };
    case 'listener-disabled':
      return { label: 'Listener disabled', reason: 'The AMT redirection listener is disabled. Check the listener setting, then use Retry now in Details.' };
    default:
      return { label: 'Unverified', reason: `AMTCommander could not verify ${name} readiness. Use Retry now in Details. If this persists, check the AMT login’s redirection permissions.` };
  }
}

export function capabilityLabel(machine: Machine, mode: 'desktop' | 'serial'): string {
  const current = machine.capabilitiesCurrent ?? (machine.lastResult === 'success' && machine.status === 'verified');
  if (current && machine.capabilities) {
    return consoleSetting(machine.capabilities, mode).label;
  }
  return machine.capabilitiesObservedAt ? 'Unavailable' : 'Unverified';
}

export function kvmEnableListenerStatus(machine: Machine): 'enabled' | 'disabled' | undefined {
  const capabilities = machine.capabilities;
  if (machine.status !== 'verified' || machine.lastResult !== 'success' || machine.profilePaused ||
      machine.capabilitiesCurrent !== true || capabilities?.desktop !== false ||
      (capabilities.desktopStatus !== 'disabled' && capabilities.desktopStatus !== 'listener-disabled')) return;
  if (capabilities.listenerStatus === 'enabled' || capabilities.listenerStatus === 'disabled') return capabilities.listenerStatus;
}

export function sessionUnavailable(machine: Machine, mode: 'desktop' | 'serial'): string | undefined {
  if (machine.status !== 'verified' || machine.lastResult !== 'success') {
    return machine.status === 'pending' ? 'Verify this machine before connecting.' : 'The AMT connection must be verified before you can connect.';
  }
  if (machine.power === 'off') return 'This machine is powered off.';
  if (machine.power === 'sleep') return 'This machine is sleeping.';
  if (machine.power === 'unknown') return 'Waiting for an observed power state.';
  if (machine.profilePaused) return 'The shared AMT login needs verification.';
  if (machine.capabilitiesCurrent === false || !machine.capabilities) return 'Console support is currently unverified.';
  return consoleSetting(machine.capabilities, mode).reason;
}

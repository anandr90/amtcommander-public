export type CheckResult = 'success' | 'unreachable' | 'auth' | 'trust' | 'identity' | 'unknown';
export type PowerState = 'on' | 'off' | 'sleep' | 'unknown';
export type PowerAction = 'on' | 'off' | 'restart';
export type OperationStatus = 'pending' | 'accepted' | 'confirmed' | 'failed' | 'unknown';

type ConsoleStatus = 'enabled' | 'disabled' | 'disabled-in-mebx' | 'listener-disabled' | 'unknown';

export interface Capabilities {
  desktopStatus?: ConsoleStatus;
  serialStatus?: ConsoleStatus;
  listenerStatus?: 'enabled' | 'disabled' | 'unknown';
  desktop: boolean;
  serial: boolean;
}

export interface Config {
  simulated: boolean;
  transport?: 'tls' | 'legacy';
  grafanaUrl?: string;
}

export interface Profile {
  id: string;
  name: string;
  username: string;
  machineCount: number;
  paused?: boolean;
}

export interface Machine {
  id: string;
  name: string;
  address: string;
  profileId?: string | null;
  status: 'pending' | 'verified' | 'attention';
  lastResult: CheckResult;
  power: PowerState;
  lastKnownPower?: PowerState;
  lastKnownPowerAt?: string | null;
  powerObservedAt?: string | null;
  powerActions?: PowerAction[];
  capabilities?: Capabilities | null;
  capabilitiesObservedAt?: string | null;
  capabilitiesCurrent?: boolean;
  profilePaused?: boolean;
  inventory?: Record<string, string> | null;
  inventoryObservedAt?: string | null;
  inventoryFieldObservedAt?: Record<string, string>;
  lastAttemptAt?: string | null;
  lastSuccessAt?: string | null;
  nextRetryAt?: string | null;
}

interface Login {
  username: string;
  password: string;
}

export interface ProfileInput extends Login {
  name: string;
}

export interface Draft {
  machineId?: string;
  address: string;
  name: string;
  profileId?: string;
  username?: string;
  password?: string;
}

export interface MachineCheck {
  checkId: string;
  result: CheckResult;
  power: PowerState;
  capabilities?: Capabilities | null;
  inventory?: Record<string, string> | null;
}

export type TelemetryMinutes = 15 | 60;

export interface MachineTelemetry {
  end: number;
  step: number;
  minutes: TelemetryMinutes;
  hostMapped: boolean;
  iface?: string;
  cpu: Array<number | null>;
  mem: Array<number | null>;
  rx: Array<number | null>;
  tx: Array<number | null>;
  power: Array<number | null>;
  age: Array<number | null>;
}

export interface Operation {
  id: string;
  machineId: string;
  targetAddress?: string;
  status: OperationStatus;
  action: PowerAction;
  observedPower?: PowerState;
  observedAt?: string | null;
  createdAt?: string;
  updatedAt?: string;
}

export class RequestError extends Error {
  constructor(message: string, readonly status: number) {
    super(message);
  }
}

async function request<T>(path: string, options: { method?: string; body?: object; key?: string; signal?: AbortSignal } = {}): Promise<T> {
  const headers = new Headers({ Accept: 'application/json' });
  if (options.body) headers.set('Content-Type', 'application/json');
  if (options.key) headers.set('Idempotency-Key', options.key);
  const response = await fetch('/api' + path, {
    method: options.method ?? 'GET',
    headers,
    credentials: 'same-origin',
    cache: 'no-store',
    redirect: 'manual',
    signal: options.signal,
    body: options.body ? JSON.stringify(options.body) : undefined,
  });

  if (response.type === 'opaqueredirect') throw new RequestError('Sign in again to refresh the fleet and open a console.', 401);
  if (!response.ok) {
    const reason = await response.json().catch(() => null) as { error?: unknown } | null;
    throw new RequestError(typeof reason?.error === 'string' ? reason.error : `Request failed (HTTP ${response.status}).`, response.status);
  }
  if (response.status === 204) return undefined as T;
  return response.json() as Promise<T>;
}

const machinePath = (id: string) => '/machines/' + encodeURIComponent(id);
const profilePath = (id: string) => '/profiles/' + encodeURIComponent(id);

export const api = {
  config: (signal?: AbortSignal) => request<Config>('/config', { signal }),
  machines: (signal?: AbortSignal) => request<Machine[]>('/machines', { signal }),
  profiles: (signal?: AbortSignal) => request<Profile[]>('/profiles', { signal }),
  createProfile: (body: ProfileInput) => request<Profile>('/profiles', { method: 'POST', body }),
  updateProfile: (id: string, body: ProfileInput) => request<Profile>(profilePath(id), { method: 'PUT', body }),
  removeProfile: (id: string) => request<void>(profilePath(id), { method: 'DELETE' }),
  check: (body: Draft) => request<MachineCheck>('/machine-checks', { method: 'POST', body }),
  saveMachine: (checkId: string, machineId?: string) => machineId
    ? request<Machine>(machinePath(machineId), { method: 'PUT', body: { checkId } })
    : request<Machine>('/machines', { method: 'POST', body: { checkId } }),
  removeMachine: ({ id, name, address }: Pick<Machine, 'id' | 'name' | 'address'>) =>
    request<void>(machinePath(id), { method: 'DELETE', body: { expectedName: name, expectedAddress: address } }),
  renameMachine: (id: string, name: string) => request<Machine>(machinePath(id), { method: 'PUT', body: { name } }),
  retry: (id: string) => request<{ attemptId: string }>(machinePath(id) + '/retry', { method: 'POST' }),
  telemetry: (id: string, minutes: TelemetryMinutes, signal?: AbortSignal) =>
    request<MachineTelemetry>(machinePath(id) + `/telemetry?minutes=${minutes}`, { signal }),
  enableKvm: (id: string, expectedAddress: string, allowListener: boolean) =>
    request<Machine>(machinePath(id) + '/kvm/enable', { method: 'POST', body: { expectedAddress, allowListener } }),
  power: (id: string, action: PowerAction, expectedAddress: string, key: string) => request<Operation>(machinePath(id) + '/power-actions', { method: 'POST', body: { action, expectedAddress }, key }),
  operation: (id: string, signal?: AbortSignal) => request<Operation>('/operations/' + encodeURIComponent(id), { signal }),
};

export function errorMessage(error: unknown): string {
  return error instanceof RequestError ? error.message : 'The app could not reach the server. Check your connection and try again.';
}

export function grafanaLink(template: string | undefined, machineId: string): string | undefined {
  if (!template?.includes('{machineId}')) return;
  try {
    const url = new URL(template.replaceAll('{machineId}', encodeURIComponent(machineId)), window.location.origin);
    if (url.protocol === 'https:' || url.protocol === 'http:') return url.href;
  } catch {
    return;
  }
}

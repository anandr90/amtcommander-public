# Application API

API calls use JSON and the same origin as the application. Errors use `{"error":"human-readable reason"}`. Machine identifiers are opaque and timestamps use UTC RFC 3339 unless otherwise noted. Passwords are write-only.

| Request | Response or request body |
|---|---|
| GET /api/config | Returns the `simulated` flag and reports the fleet-wide device `transport` in live mode. `transport` is `tls` by default or `legacy` for plaintext AMT connections with Digest authentication. |
| GET /api/profiles | Array of `{id,name,username,machineCount}`. |
| POST /api/profiles | `{name,username,password}` → profile metadata. |
| PUT /api/profiles/{id} | `{name,username,password}` → updated metadata. A blank password keeps the stored value. |
| GET /api/machines | Array of machine details. |
| GET /api/machines/{id} | `{id,name,address,profileId,status,lastResult,power,capabilities,inventory,lastAttemptAt,lastSuccessAt,nextRetryAt}`. Status is pending, verified, or attention. lastResult is success, unreachable, auth, trust, identity, or unknown. Desktop and serial capability flags are meaningful after verification. |
| GET /api/machines/{id}/telemetry?minutes=60 | Returns the last 15 or 60 minutes of Prometheus samples for an enrolled machine. The default is 60. |
| POST /api/machine-checks | `{machineId?,name,address,profileId?,username?,password?}` → `{checkId,result,power,capabilities,inventory}`. Use a profile ID or machine-only credentials. An edit can retain existing machine-only credentials. |
| POST /api/machines | `{checkId}` → saved machine. An unreachable check may be saved as pending. |
| PUT /api/machines/{id} | `{checkId}` commits a checked edit, or `{name}` changes only the display name. |
| DELETE /api/machines/{id} | Confirm with `{expectedName,expectedAddress}`. Returns 204 and removes the enrollment and its machine-only credential, stops polling, and closes its consoles. Shared logins, audit entries, and historical power receipts are retained. Returns 409 if the target changed or a power or KVM change is in progress. |
| POST /api/machines/{id}/retry | Requests a read-only verification. Refresh details for the result. |
| POST /api/machines/{id}/kvm/enable | Send `{expectedAddress,allowListener}` for one verified machine. Returns the updated machine after firmware confirms KVM and the listener are enabled. |
| POST /api/machines/{id}/power-actions | `{action:"on"\|"off"\|"restart",expectedAddress?}` with an Idempotency-Key header → `{id,status,action,targetAddress}`. When supplied, the confirmed address must still match the machine. |
| GET /api/operations/{id} | Power receipt with status pending, accepted, confirmed, failed, or unknown. |
| POST /api/machines/{id}/sessions | Create a Desktop or Serial session. The session component owns the scoped ticket, consent, capture, and cleanup. |

After a current authenticated probe, the `desktop` and `serial` flags indicate whether AMTCommander can offer Connect. Optional `desktopStatus` and `serialStatus` values describe the observed settings using `enabled`, `disabled`, `listener-disabled`, `disabled-in-mebx` (desktop only), or `unknown`. The independent `listenerStatus` can be `enabled`, `disabled`, or `unknown`. A false flag without a status in an older observation means readiness is unverified. These reads do not change firmware or establish a console session.

On the Desktop tab, **Enable KVM** is available for verified machines reporting remotely disabled KVM or a disabled listener. If the shared redirection listener is off, the operator must also approve opening it. This can make previously enabled Serial-over-LAN or IDE redirection reachable. AMTCommander preserves their enable flags and the local consent policy. A local Intel MEBx block requires a firmware change at the machine, as described in [Intel’s KVM enable procedure](https://software.intel.com/sites/manageability/AMT_Implementation_and_Reference_Guide/WordDocuments/enabledisablethekvminterface.htm). A timeout or partial change triggers a read-only check. No write is replayed and no session starts automatically.

The transport refers to the connection from the application server to AMT devices. Legacy management and console traffic are unencrypted. Browser API and WebSocket traffic use the application's HTTPS origin and Authentik in live mode.

The simulator accepts **node-01.example.test** (reachable), **offline.example.test** (unreachable), **pending.example.test** (recovers on the second probe) and **untrusted.example.test** (certificate error). Use **kvm-disabled.example.test** to exercise the enable flow with a disabled shared listener. Both username and password are required. The password `rejected` produces a credential failure. Simulation is local and never dials these addresses.

The read-only `GET /healthz` endpoint returns HTTP 204 when the web service is responding. Use the machine's latest authenticated observation to check device reachability.

## Console telemetry

Configure the server with `AMTC_PROMETHEUS_URL` for AMT history. To add host measurements, set `AMTC_PROMETHEUS_MAP_FILE` to a server-readable JSON file keyed by the enrolled machine ID. Each value contains the exact Prometheus target labels and a single network interface, for example `{"machine-id":{"job":"node-exporter","instance":"host.example.test:9100","interface":"eth0"}}`. Restart the application after a mapping change. Display names and AMT management addresses can differ from host identities. Choose one physical interface or bridge to avoid counting the same traffic twice. Keep installation-specific mappings out of source control.

The response gives the end of the window as Unix seconds (`end`), the interval in seconds (`step`), the window length (`minutes`), and aligned arrays ordered oldest first. `cpu` is percent busy across CPU cores, `mem` is the percent of total memory unavailable, and `rx` and `tx` are receive and send rates in decimal megabits per second. CPU and network use five-minute rates. `power` is 0 for off, 1 for on, or 2 for sleep. `age` is the number of seconds since the last successful AMT verification at each sample. Missing observations are null. An absent host mapping sets `hostMapped` to false and leaves AMT history available. With a host mapping, `iface` names the selected interface.

Queries originate from the application server and are scoped to the machine. Browsers cannot submit PromQL or select another query target. The endpoint returns 503 when telemetry is unconfigured and 502 when it cannot retrieve any of the requested series because of an upstream failure. Telemetry is independent of the console session and does not trigger AMT operations.

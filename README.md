# AMTCommander

AMTCommander is a web console for Intel Active Management Technology (AMT). Open a machine to use remote desktop (KVM), Serial over LAN, power controls, and hardware inventory. Desktop and serial sessions start in view-only mode. With Prometheus, the same screen shows AMT power history alongside the operating system’s CPU, memory, and network activity.

[Try the simulator](#try-the-simulator) · [Connect real machines](#connect-real-machines) · [Set up Prometheus](#set-up-prometheus)

## Try the simulator

You need Git, Go 1.25 or later, and the latest patched Node.js 22.x with npm (at least 22.23.4 for the [Brotli security fix](https://nodejs.org/en/blog/vulnerability/october-2026-security-releases)). Node builds the browser UI. Go serves it. You can try the console without AMT hardware, a reverse proxy, or Prometheus.

```sh
git clone https://github.com/anandr90/amtcommander-public.git
cd amtcommander-public
npm --prefix web ci
npm --prefix web run build
go run ./cmd/amtcommander
```

1. Open [AMTCommander on localhost](http://127.0.0.1:8234) and choose **Add machine**.
2. Enter `Demo node` as the display name and `node-01.example.test` as the AMT hostname. Choose **This machine only** and enter made-up AMT credentials.
3. Click **Test connection**, then **Save machine**. Open **Desktop** or **Serial** to try the console. To try the pending-host workflow, add `pending.example.test` and choose **Save as pending**.

The default simulator binds to loopback and makes no AMT device connections. It keeps its fleet between runs. Press Ctrl+C to stop it. Subsequent commands assume the repository root as the working directory.

## Connect real machines

Use a server that can reach the machines’ AMT management addresses. Each machine needs provisioned AMT and a working AMT login. Set up an authenticating HTTPS reverse proxy first. Allow only your operator group. Everyone admitted to the app shares its fleet and login library.

The example below runs the app from source on the same trusted host as the proxy. Build the web UI as in the simulator steps. Use a separate state directory for live mode.

1. **Create private storage and a key.** Run as the account that will run AMTCommander. Generate the key once. On an existing installation, use the original key. Back up the key and fleet database securely.

   ```sh
   umask 077
   export AMTC_STATE_DIR="$HOME/.amtcommander-live/state"
   export AMTC_KEY_FILE="$HOME/.amtcommander-live/storage.key"
   mkdir -p "$AMTC_STATE_DIR"
   (set -C; openssl rand -base64 32 > "$AMTC_KEY_FILE")
   ```

2. **Set your origin and management network.** Replace the example HTTPS origin, documentation subnet, and CA path. The origin must have no trailing slash. The CA file must contain the PEM certificate authority that signs your AMT devices’ certificates.

   ```sh
   export AMTC_MODE=live
   export AMTC_ORIGIN=https://console.example.test
   export AMTC_LISTEN=127.0.0.1:8234
   export AMTC_PROXY_CIDRS=127.0.0.1/32
   export AMTC_NETWORKS=192.0.2.0/24
   export AMTC_TRANSPORT=tls
   export AMTC_CA_FILE="$HOME/.amtcommander-live/amt-ca.pem"
   go run ./cmd/amtcommander
   ```

3. **Route the proxy to the app.** Forward HTTP and WebSockets to the app listener. Preserve the external `Host` and browser `Origin`. Strip client-supplied `X-Authentik-Uid` and have the proxy set exactly one value from the authenticated user. Only trusted proxy traffic should reach the backend. For a separate proxy host or container, adjust the listener, firewall, and `AMTC_PROXY_CIDRS` to the actual proxy source address.
4. **Sign in at your HTTPS origin** and choose **Add machine**. Supply the device’s AMT address. Choose **New shared login** to reuse a credential across machines or **This machine only** for an override. Test the connection and save the machine.

TLS is the default. For older hardware that only supports plaintext AMT, `AMTC_TRANSPORT=legacy` removes the device CA requirement and leaves management and console traffic unencrypted between the server and **every** enrolled device. Browser access still requires HTTPS and authentication.

**Container option.** Build the [Dockerfile](Dockerfile) with `docker build --pull -t amtcommander .`. For live mode, pass the same settings to the container. Mount a persistent writable state directory and read-only key, CA, and optional mapping files at their configured **container paths**. Grant the image’s non-root user access. Set the in-container listeners explicitly, for example `AMTC_LISTEN=:8080` and `AMTC_METRICS_LISTEN=:9090`, on networks restricted to your proxy and scraper respectively. Inside a container, loopback refers to that container.

## Set up Prometheus

There are two connections to configure. **Prometheus scrapes** AMTCommander’s `/metrics` endpoint for AMT history and a node exporter for each Linux host’s OS measurements. **AMTCommander queries** the Prometheus HTTP API to draw the charts. Grafana is optional. To link the Details view to your own dashboard, set `AMTC_GRAFANA_URL` to its HTTPS URL with `{machineId}` where the machine ID belongs.

### 1. Scrape the app and your hosts

Install [Prometheus](https://prometheus.io/docs/prometheus/latest/getting_started/) if needed. For host charts, run [node_exporter on each monitored Linux host](https://prometheus.io/docs/guides/node-exporter/). If Prometheus already scrapes those hosts, keep the existing exporter jobs.

Add the relevant jobs to the existing `scrape_configs` in your [Prometheus configuration](https://prometheus.io/docs/prometheus/latest/configuration/configuration/). This example assumes Prometheus and AMTCommander run directly on the same host. Replace the node target with your exporter’s reachable host and port.

```yaml
scrape_configs:
  - job_name: amtcommander
    scrape_interval: 30s
    static_configs:
      - targets: ['127.0.0.1:9097']
  - job_name: node-exporter
    scrape_interval: 30s
    static_configs:
      - targets: ['node-01.example.test:9100']
```

The resulting AMT series must have `job="amtcommander"`. The node exporter job may have any name. If Prometheus runs elsewhere, set `AMTC_METRICS_LISTEN` to a private address reachable by the scraper and update its target. The metrics listener has no built-in authentication. Limit access to the scraper.

Validate with `promtool check config /path/to/prometheus.yml`, then reload or restart Prometheus. In its query UI, check that `up{job="amtcommander"}` and your exporter’s `up` series both return **1**. Once a machine is enrolled, `amtcommander_machine_status{job="amtcommander"}` should include a `machine_id`.

### 2. Match an enrollment to its exporter

| Value | Where to find it |
| --- | --- |
| Machine ID | Open the machine in AMTCommander. In `#/machines/<id>/desktop`, copy the part between `machines/` and the next slash. You can also open `/api/machines` on the signed-in app origin and match its `id` and `name`. |
| `job` and `instance` | Run `node_uname_info` in Prometheus. Find the row for the intended host by `nodename`, then copy its **exact** `job` and `instance` labels, including the port if present. The OS exporter and AMT firmware can have different addresses. |
| `interface` | Run `node_network_receive_bytes_total{job="node-exporter",instance="node-01.example.test:9100"}` with the labels you just found. Copy the `device` label of the interface you want to chart. Choose one interface or bridge to avoid double counting. |

Create a JSON file **outside the repository**, for example `$HOME/.amtcommander-live/telemetry-hosts.json`. Replace the key and all three values below with your own. Add one entry per enrolled machine that needs host charts.

```json
{
  "REPLACE_WITH_MACHINE_ID": {
    "job": "node-exporter",
    "instance": "node-01.example.test:9100",
    "interface": "eth0"
  }
}
```

### 3. Enable and verify the charts

Stop the app and set these variables in the **same environment** as its other settings. Change the URL if Prometheus runs elsewhere. Use the Prometheus server’s base URL, without `/metrics`, `/api/v1`, or embedded credentials. The app process needs network access and, for HTTPS, trust in the server certificate.

```sh
export AMTC_PROMETHEUS_URL=http://127.0.0.1:9090
export AMTC_PROMETHEUS_MAP_FILE="$HOME/.amtcommander-live/telemetry-hosts.json"
go run ./cmd/amtcommander
```

Open a machine’s **Desktop** or **Serial** tab. **Machine telemetry** appears below **Verification / Listener / Session**. Switch between **15m** and **1h** to see CPU usage, memory used, network receive/send, AMT power history, and time since the last successful AMT verification. A console connection is unnecessary. The panel refreshes about every 30 seconds with one-minute samples. Allow a few scrapes for rates to appear.

| If you see… | Check… |
| --- | --- |
| Telemetry is unconfigured | Set `AMTC_PROMETHEUS_URL` in the running process and restart it. This URL alone enables AMT history. |
| AMT history but no host mapping | Check the machine ID and `AMTC_PROMETHEUS_MAP_FILE`. The app reads mappings at startup. Restart it after edits. |
| Missing host samples or network only is blank | Match the actual `job`, `instance`, and `device` labels. Check that the exporter supplies Linux CPU and memory metrics. A gap means no usable sample. A measured zero is displayed as zero. |
| No AMT history or Prometheus is unavailable | Check the `amtcommander` scrape job and its `machine_id` label. Verify the server can reach the Prometheus query API. In the signed-in browser, `/api/machines/<id>/telemetry?minutes=15` shows the underlying samples. |

Keep runtime environment files, real host mappings, private keys, and database backups out of Git.

## Development

Run `go vet ./...` and `go test -race ./...` for the backend. The [verification workflow](.github/workflows/ci.yml) also builds the UI and runs Playwright against the simulator. See the [application API](docs/api.md), [console session behavior](docs/sessions.md), and [third-party notices](internal/session/licenses/NOTICE.md).

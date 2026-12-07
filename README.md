# AMTCommander

AMTCommander is a web console for Intel Active Management Technology (AMT). It provides remote desktop (KVM), Serial over LAN, power controls, hardware inventory, and Prometheus metrics for a shared fleet. Desktop and serial sessions open in view-only mode. Operators can take control explicitly, subject to the machine’s AMT consent policy.

## Try it locally

The simulator needs Go 1.25 or later and Node.js 22 with npm. From the repository root, run

```sh
npm --prefix web ci
npm --prefix web run build
go run ./cmd/amtcommander
```

Open [the local console](http://127.0.0.1:8234). Choose **Add machine**, enter `node-01.example.test`, and use any made-up username and password. The simulator makes no device connections. Use `pending.example.test` to try saving an unreachable machine and retrying it.

## Connect real machines

Live mode needs provisioned Intel AMT devices, a writable state directory, and an HTTPS reverse proxy that authenticates users. Restrict access to the intended operator group at the proxy. All admitted operators share one fleet and login library.

| Setting | Purpose |
| --- | --- |
| `AMTC_MODE` | Set to `live` to connect to AMT devices. The default is `simulator`. |
| `AMTC_ORIGIN` | Exact external HTTPS origin without a trailing slash. |
| `AMTC_PROXY_CIDRS` | Trusted proxy source addresses, in CIDR notation. The proxy must strip client-supplied `X-Authentik-Uid` headers and set that header from the authenticated identity. Restrict network access to the backend. |
| `AMTC_NETWORKS` | Comma-separated management CIDRs the backend may contact. |
| `AMTC_STATE_DIR` | Persistent directory for the fleet database and encrypted device credentials. |
| `AMTC_KEY_FILE` | Path to a protected file containing a base64-encoded, randomly generated 32-byte storage key. Keep a secure backup alongside the database backup. |
| `AMTC_CA_FILE` | PEM file containing the trusted CA for AMT device certificates in TLS mode. |
| `AMTC_TRANSPORT` | Defaults to `tls`. Use `legacy` only when you accept unencrypted management and console traffic between the server and devices. |
| `AMTC_LISTEN`, `AMTC_METRICS_LISTEN` | Application and Prometheus listener addresses. The metrics listener has no built-in authentication. Restrict it to your monitoring service. |
| `AMTC_GRAFANA_URL` | Optional HTTPS dashboard link. Use `{machineId}` where the machine identifier belongs. |

The repository includes a Dockerfile for building the application image. Supply your own proxy, certificates, storage, and runtime configuration.

## Development

Run `go vet ./...` and `go test -race ./...` for the backend. Browser integration tests use Playwright and the local simulator. See the [verification workflow](.github/workflows/ci.yml) for the test commands and isolated state directory used for each browser suite.

See the [application API](docs/api.md), [console session behavior](docs/sessions.md), and [third-party notices](internal/session/licenses/NOTICE.md).

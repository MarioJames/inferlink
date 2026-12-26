# inferlink

A transparent gateway to inference services inside a private network, with
end-to-end encryption and resumable responses. The connector dials out, so the
private network opens no inbound port.

Callers send ordinary HTTPS requests to a tunnel's base URL. The gateway
forwards method, path, headers and body unchanged and never interprets them, so
it works the same whatever API the upstream speaks: OpenAI, Anthropic, Google
AI or anything else over HTTP. Credentials stay the upstream's own; a caller
passes whatever key the upstream expects.

| Program | Runs in | Role |
| --- | --- | --- |
| `inferlink-relay` | Relay network | The gateway: accepts caller requests and connector sessions, encrypts each request end to end to the connector, resumes interrupted responses, and manages pairing and certificates. |
| `inferlink` | Private network | Opens outbound sessions and proxies requests to one inference server. |
| `inferlink-desktop` | Your desktop | Native GUI over the `inferlink` CLI: pairs tunnels, monitors upstreams and optionally starts/stops local inference services. |

## Get started

Install the latest `inferlink` connector binary from GitHub Releases (verifies `SHA256SUMS.txt` automatically):

```sh
curl -fsSL https://github.com/<owner>/<repo>/releases/download/latest/install.sh | sh
# Private repository: pass GITHUB_TOKEN / GH_TOKEN
# Custom mirror/proxy: pass --base-url https://dl.example.com/inferlink/latest
```

Or build the relay, connector and deployment key generator from source.

```sh
go build -o bin/ ./cmd/...
umask 077
bin/inferlink-keygen > inferlink.env
```

Load the generated environment into the relay, set the Redis URL, domain,
connector URL and advertised peer address, then start `bin/inferlink-relay`.
Expose the connector and data listeners through HTTPS ingress or configure the
relay's TLS certificate and key files. Point wildcard DNS for your domain at
the data listener.

Create a tunnel through the internal management API.

```sh
curl -fsS http://127.0.0.1:9080/v1/tunnels \
  -H "Authorization: Bearer $INFERLINK_API_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"owner":"example"}'
```

Use the returned `serverUrl` and `token` to pair a connector (add `-d` to run in
the background and `--name` to label an instance on hosts running multiple
upstreams).

```sh
inferlink connect -d --name vllm --server "$serverUrl" --token "$token" --upstream http://127.0.0.1:8000
inferlink list
inferlink status vllm
inferlink logs vllm -n 50
inferlink doctor vllm
```

To manage the lifecycle on Linux hosts without or with systemd:

```sh
inferlink stop vllm && inferlink start vllm
inferlink install vllm        # installs inferlink-<connectId>.service
inferlink uninstall vllm      # removes systemd unit, keeps local state (--purge to delete)
inferlink remove vllm         # unpairs on relay, stops, wipes key.pem and removes local state (--local-only to skip relay)
```

After an interactive `inferlink connect -d` succeeds on Linux with systemd,
the terminal offers to install the connection as a service. Accepting enables
automatic startup. System services start at boot, and user services normally
start at sign-in. Skipping keeps the detached connection running. JSON and
non-interactive calls skip the question.

Terminal messages follow `INFERLINK_LANG`, then `LC_ALL`, `LC_MESSAGES` and
`LANG` (the first non-empty value wins): `zh-TW`, `zh-HK`, `zh-MO` and
`zh-Hant` show Traditional Chinese, other `zh` values Simplified Chinese, and
any other language English. Unset, `C` and `POSIX` keep Simplified Chinese.
JSON output, the daemon log and the systemd journal always keep Simplified
Chinese text.

```sh
INFERLINK_LANG=en inferlink status vllm
```

The CLI exposes a stable `--json` contract for agents and the desktop app:
`version`, `connect`, `start`, `stop`, `restart`, `install`, `uninstall`,
`remove`, `list`, `status` and `doctor` write machine-readable output and share
one error envelope while keeping their exit codes. The schemas are in
[docs/cli-json-contract.md](docs/cli-json-contract.md).

`list --check --json` probes every instance's relay and upstream concurrently
and reports a structured `upstreamProbe` (state, engine, models, latency,
endpoint, HTTP status), which makes it the entry point for monitoring local
inference services:

```sh
inferlink list --check --json
```

## Desktop app

`inferlink-desktop` (in [desktop/](desktop/)) is a native desktop GUI built
with [egoist/mygo](https://github.com/egoist/mygo) and
[lobehub/lobe-mygo](https://github.com/lobehub/lobe-mygo). Tunnel operations
run the `inferlink` CLI with `--json` and render the decoded result instead of
reimplementing the connector, so humans use the GUI and agents use the CLI
against one contract. The app monitors tunnels and local inference upstreams
(vLLM, SGLang, Ollama), tails logs, runs doctor, and can optionally bind
start/stop commands (or a systemd user unit) to a local upstream.

Build both binaries side by side (Go 1.27 or newer) so the desktop app finds
its sibling `inferlink` binary automatically:

```sh
./desktop/scripts/build-desktop.sh
# → dist/desktop/inferlink and dist/desktop/inferlink-desktop
```

Pass `--out <dir>` to build elsewhere, or set `INFERLINK_CLI_BIN` to point the
app at an existing `inferlink` binary.

Send requests to the returned `baseURL` exactly as you would send them to the
upstream itself; any path, method and headers pass through. For example,
against an OpenAI-compatible upstream:

```sh
curl -fsS "$baseURL/v1/models" -H "Authorization: Bearer $UPSTREAM_API_KEY"
```

Between the relay and the connector every request travels inside a TLS session
that terminates in the connector, so relay replicas and the public network in
between carry only ciphertext. Responses are streamed as bytes; when the
connector reconnects mid-response the relay resumes from the last delivered
byte, whatever the response format. Configure an optional source CIDR allowlist on the data listener and
select a trusted proxy header if your ingress supplies the source address.

See [CONTRACT.md](CONTRACT.md) for the deployment configuration, management API,
Redis keys and wire protocol.

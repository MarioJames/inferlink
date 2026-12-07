# inferlink protocol and deployment

A connector dials out from a private network to a relay and serves one upstream.
The relay is a transparent gateway: per tunnel it accepts ordinary HTTP(S)
requests, carries them to the connector inside an end-to-end encrypted session
and resumes interrupted responses. It never interprets a request or response,
so the upstream may speak any HTTP API (OpenAI, Anthropic, Google AI, …). A
caller needs only the HTTPS base URL and any credentials required by the upstream.

| Program | Role |
| --- | --- |
| Relay (`inferlink-relay`) | Manages tunnels and certificates, accepts connector sessions and proxies HTTP requests. |
| Connector (`inferlink`) | Dials the relay, verifies request tickets and proxies one upstream, with concurrency limits and response buffering. |

Each tunnel has a 12-character lowercase alphanumeric `connectId`, an opaque
`owner` assigned by the management client and at most one online connector
instance. The connector keeps two sessions per instance by default.
`internal/proto/testdata/vectors.json` pins the ticket, connect and pairing
encodings.

## Deployment configuration

Relay replicas share the domain, Redis, CA, and ticket signing key. Point wildcard
DNS for `*.<domain>` to the data ingress and expose it over HTTPS. The connector
ingress must support WebSocket upgrades. The peer listener is for relay replicas
and the management listener is for management clients on an internal network.

| Relay environment variable | Meaning | Default |
| --- | --- | --- |
| `INFERLINK_LISTEN_PUBLIC` | Connector HTTP(S) listener | `:8443` |
| `INFERLINK_LISTEN_DATA` | Gateway HTTP(S) data listener for callers | `:9443` |
| `INFERLINK_LISTEN_PEER` | Replica TCP listener | `:9444` |
| `INFERLINK_LISTEN_INTERNAL` | Management HTTP listener | `:9080` |
| `INFERLINK_PEER_ADDR` | Advertised replica address, `host:port` | `INFERLINK_POD_IP` with port 9444, otherwise required |
| `INFERLINK_POD_IP` | Replica IP used to derive the peer address | Unset |
| `INFERLINK_REDIS_URL` | Shared Redis URL | Required |
| `INFERLINK_DOMAIN` | DNS suffix for tunnel hostnames | Required |
| `INFERLINK_BASE_URL_PORT` | Port callers use to reach the data listener; included in the returned `baseURL` when not 443 | `443` |
| `INFERLINK_CA_CERT` | Tunnel CA certificate PEM | Required |
| `INFERLINK_CA_KEY` | Matching ECDSA P-256 CA private key PEM | Required |
| `INFERLINK_TICKET_PRIVATE_KEY` | Ed25519 ticket private key, PKCS#8 PEM | Required |
| `INFERLINK_API_TOKEN` | Management API Bearer token | Required |
| `INFERLINK_SERVER_URL` | External connector URL returned as `serverUrl` | Required |
| `INFERLINK_TLS_CERT` | TLS certificate file for the connector and data listeners | Empty, serve HTTP behind TLS termination |
| `INFERLINK_TLS_KEY` | TLS private key file for the connector and data listeners | Empty, serve HTTP behind TLS termination |
| `INFERLINK_ALLOWED_CALLER_CIDRS` | Comma-separated caller CIDRs | Empty, allow all callers |
| `INFERLINK_TRUSTED_PROXY_HEADER` | Source header from the directly connected proxy | Empty, use the TCP peer address |
| `INFERLINK_DRAIN_TIMEOUT` | Maximum time to wait for routed transfers on shutdown | `3600s` |

`inferlink-keygen` generates the CA, ticket key and management token. PEM
variables accept multiline values or literal backslash-n sequences. When using
direct TLS, provide both TLS files and a certificate covering the connector
hostname and wildcard data hostname. These listener credentials are independent
of the tunnel CA. The connector takes its server URL, pairing token and upstream
URL through command-line flags and saves its identity and settings locally.

## Relay

| Listener | Routes |
| --- | --- |
| Connector | `GET /v1/connect`, `POST /v1/pair`, `POST /v1/renew`, `POST /v1/unpair`, `GET /healthz` |
| Data | Ordinary HTTP requests with `Host: <connectId>.<domain>` |
| Peer | Inner TLS from other relay replicas, routed by SNI to local sessions |
| Management | `/v1/tunnels`, `GET /healthz` |

### Gateway (data listener)

The relay forwards the method, path, query, end-to-end headers (including
`Authorization`) and body through the connector. Upstream status, end-to-end
headers and body are streamed back without decompression or redirect following.
The relay supplies the inner TLS hostname and an Ed25519 ticket. The ticket
binds the persisted owner and connectId to a fresh request ID (`rid`).

An invalid Host or an unknown or revoked tunnel returns 404. An existing
offline tunnel returns 503 with a JSON error. When connector concurrency is
exhausted for the configured queue wait, the relay passes through the
connector's 429 and `Retry-After: 5`.

With a CIDR allowlist, disallowed sources return 403. Configure
`INFERLINK_TRUSTED_PROXY_HEADER=X-Forwarded-For` to trust the last IP address
appended by the directly connected proxy, or `X-Real-IP` to trust a single IP
address set by that proxy. Restrict access to the data listener to that proxy
when using either setting. A missing or malformed trusted source is rejected
when the allowlist is active. The default uses the TCP peer and ignores source
headers.

On a body read failure after response headers, the relay reopens inner TLS and
requests the remainder using the same `rid` and the count of bytes delivered.
It retries with delays of 0.5, 1, 2, 4 and then 8 seconds, up to 60 seconds
without progress. A 410 or an exhausted retry window terminates the response.
The relay sends the connector a cancellation when the caller disconnects.
The original HTTP request is sent once.

The relay selects local sessions round-robin. If it has no local session, it
dials a live peer from Redis. The peer reads the TLS ClientHello (up to 16 KiB
with a 5-second deadline), routes by SNI, and copies the encrypted stream to a
local session. The peer never forwards to another replica.

### Connect (`GET /v1/connect`)

WebSocket upgrade, subprotocol `inferlink.v1`, binary messages wrapped
as a `net.Conn` (`github.com/coder/websocket` `NetConn`). Headers:

- `X-Tunnel-Cert`: base64 DER of the connector leaf.
- `X-Tunnel-Instance`: 32 lowercase hex, random per connector process.
- `X-Tunnel-Timestamp`: unix seconds.
- `X-Tunnel-Signature`: base64 ECDSA-SHA256 (ASN.1) over
  `"tunnel-connect\n<connectId>\n<instance>\n<timestamp>"` with the leaf key.

The relay rejects before upgrading, with the JSON error envelope:

| Check | Status, code |
| --- | --- |
| chain to `INFERLINK_CA_CERT`, validity, ClientAuth, SANs (`proto.VerifyTunnelCert`) | 401 `CERT_INVALID` |
| timestamp within ±120 s | 401 `CLOCK_SKEW` |
| signature | 401 `SIGNATURE_INVALID` |
| `il:revoked:<connectId>` exists | 401 `REVOKED` |
| key fingerprint matches the stored pairing | 401 `CERT_INVALID` |
| another live instance (Redis) | 409 `CONFLICT` |

After the upgrade the **relay is the yamux client** (opens streams), the
**connector is the yamux server** (accepts streams). yamux config on both
sides: `KeepAliveInterval` 15 s, `ConnectionWriteTimeout` 30 s,
`MaxStreamWindowSize` 1 MiB, `AcceptBacklog` 256, logger off.

### Pair and renew

Both public endpoints accept up to 64 KiB of JSON. The connector sends the
existing `proto.PairRequest` or `proto.RenewRequest` and receives
`proto.IssueResponse` on success. JSON errors use
`{"error":{"code":"…","message":"…"}}`.

- Pairing tokens have the form
  `tw1.<base64url(owner)>.<connectId>.<base64url(32 random bytes)>`.
  Tokens last 30 minutes. Redis stores the SHA-256 of the ASCII secret.
  The connector submits the historical `tenantId` field with the owner value,
  a base64 DER CSR, and base64 HMAC-SHA256 of its CSR using the derived key.
  The relay checks proof in constant time and consumes the code atomically
  with recording the key fingerprint. Expiry and reuse return
  `PAIRING_EXPIRED`. A wrong token or owner returns `PAIRING_INVALID`.
- The CSR must have a valid signature and an ECDSA P-256 key. The relay issues
  a 30-day certificate with a random 128-bit serial, a 5-minute start-time
  allowance, DNS SAN `<connectId>.<domain>` and URI SAN
  `urn:inferlink:tenant:<owner>`. The owner is percent-encoded in the URI when
  needed to preserve opaque values. The leaf has ServerAuth and ClientAuth.
  The response includes the CA and ticket verification public key.
- Renewal verifies the leaf and CA, allowing a leaf expired for less than 30
  days. It verifies the current key's signature over `proto.RenewMessage`,
  timestamp within ±120 seconds, the stored owner and fingerprint, and the
  same public key in the new CSR. Renewal preserves the fingerprint.
- Unpair (`POST /v1/unpair`) verifies the leaf and CA (allowing up to 30 days
  past expiry), timestamp within ±120 seconds, the current key's signature over
  `proto.UnpairMessage` (`"tunnel-unpair\n<connectId>\n<timestamp>"`), and the
  stored owner and fingerprint. On match it atomically removes `fingerprint` from
  `il:tunnel:<connectId>`, deletes `il:conn:<connectId>`, broadcasts on
  `il:revoke` to disconnect live sessions across replicas, and returns `204`.
  It does not set `il:revoked:<connectId>`, so the tunnel remains reusable by
  issuing a new pairing code from the management API while the unpaired key is
  immediately invalidated everywhere.

### Management API

`Authorization: Bearer <INFERLINK_API_TOKEN>` is required on all tunnel routes.
The relay compares the Bearer credential in constant time.

| Method | Path | Request | Success |
| --- | --- | --- | --- |
| POST | `/v1/tunnels` | `{"owner":"…"}` | 201 `{connectId, baseURL, serverUrl, token, tokenExpiresAt}` |
| POST | `/v1/tunnels/{connectId}/pairing` | Empty | 200 `{serverUrl, token, tokenExpiresAt}` |
| GET | `/v1/tunnels?id=a&id=b` | Up to 100 IDs | 200 `{tunnels:{[connectId]:{paired, online, connectedAt?, sessions}}}` |
| DELETE | `/v1/tunnels/{connectId}` | Empty | 204 |

`baseURL` is `https://<connectId>.<domain>` without a path. The token
expiry and earliest live connection time use RFC 3339. `paired` records
whether pairing has completed. `sessions` counts live replica registrations
and `connectedAt` is omitted when offline. Issuing a new code invalidates the
previous one and preserves paired status. To pair a replacement connector, use
a fresh state directory. On successful replacement pairing, the registered
fingerprint changes. Deletion permanently revokes the ID, clears its pending
pairing code and online registry, and disconnects its sessions across replicas.

### Redis keys

| Key | Contents and lifetime |
| --- | --- |
| `il:tunnel:<connectId>` | Persistent hash of owner and, once paired, key fingerprint |
| `il:pairing:<connectId>` | Hex-encoded pairing key with 30-minute expiry |
| `il:revoked:<connectId>` | Persistent revocation marker |
| `il:conn:<connectId>` | Hash from peer address to `<instance>\|<connectedAtUnix>\|<lastSeenUnix>`. Refreshed every 10 seconds with a 60-second TTL. Entries older than 30 seconds are ignored. |
| `il:revoke` | Pub/Sub channel carrying revoked connectIds |

The registry rejects a second live instance atomically and permits multiple
sessions from the same instance. On SIGTERM, the relay withdraws its registry
fields, closes the connector listener, and sends yamux `GoAway`. The data
listener prefers other replicas and uses a local session if no peer is
registered. The relay exits when active transfers finish or the drain timeout
elapses.

## Connector

### Command line

```
inferlink connect --server <url> --token <code> --upstream <url> [-d] [--pair-only] [--name <alias>] [--json] [flags]
inferlink run [target] [flags]
inferlink start [target | --all] [--log-file <path>] [--json]
inferlink stop [target | --all] [--json]
inferlink restart [target | --all] [--log-file <path>] [--json]
inferlink list [--check] [--json]
inferlink status [target] [--check] [--json]
inferlink logs [target] [-n <lines>] [-f]
inferlink install [target] [--json]       # writes and enables inferlink-<connectId>.service
inferlink uninstall [target] [--purge] [--local-only] [--json]
inferlink remove [target] [--local-only] [--json]  # aliases: ls -> list, rm -> remove
inferlink doctor [target] [--json]
inferlink version [--json]                # or --version / -v
```

- `connect` pairs when the resolved state dir has no identity, otherwise reuses
  it (the token is ignored when its connectId equals the stored one; a different
  connectId is an error that names `--state-dir`). The pairing token may be
  supplied via `--token`, `--token-stdin`, or `INFERLINK_TOKEN` (cleared from
  the process environment immediately after read). `--server`, `--upstream`,
  `--name` and runtime flags are persisted in `state.json` so `run`, `start`,
  `restart` and `systemd` units reuse them. Pass `-d`/`--daemon` to pair in the
  foreground and launch a detached background `run` child (without the pairing
  token on its command line), or `--pair-only` to persist state and exit.
- After the detached connection is ready on Linux with systemd, an interactive
  foreground terminal offers to enable its service. The default answer keeps
  the detached connection. The prompt reads from the controlling terminal,
  independently of `--token-stdin`. JSON and non-interactive calls skip it.
- State root and multi-instance layout: `--state-root` defaults to
  `/var/lib/inferlink` for root, else `$XDG_STATE_HOME/inferlink`
  (`~/.local/state/inferlink` by default). New tunnels are stored under
  `<state-root>/tunnels/<connectId>/` and may be addressed by `--name` or
  `connectId`. An explicit `--state-dir <dir>` overrides the multi-instance
  layout, and a legacy flat `<state-root>/state.json` is automatically
  recognized as `default`. Files, all 0600, written to a temp file and renamed:
  `state.json`, `key.pem` (PKCS#8 ECDSA P-256, written only after pairing
  succeeds; overwritten with zeros before deletion in `remove`),
  `connector.lock` (flock + PID held for the process lifetime), `control.sock`
  (0600 local Unix domain socket serving `GET /status` and `POST /stop` while
  running, falling back to a short runtime directory if the path exceeds 96
  bytes), and `daemon.log` / `daemon.log.1` (0600, 10 MiB rotation, daemon mode
  only).
- `state.json`: `{"version":1,"name"?,"connectId","tenantId","server","upstream",
  "options"?,"certificate" (PEM),"caCertificate" (PEM),"ticketPublicKey" (PEM),
  "domain","fingerprint"}`.
- Flags (with defaults): `--sessions 2`, `--max-concurrency 32`,
  `--queue-timeout 30s`, `--resume-window 60s`, `--resume-buffer 16MiB`
  (per request), `--resume-buffer-total 512MiB`, `--ca-file` (extra roots for
  the server's TLS), `--upstream-ca-file` (roots for an https upstream),
  `--allow-admin-paths` (off).
- Zero business-data retention: neither `inferlink-relay` nor `inferlink`
  persists request/response bodies, upstream credentials, or request paths/query
  strings to disk or logs. HTTP server `ErrorLog` outputs on both sides emit
  only sanitized control-plane events, and `resumeStore` zeroes response buffers
  in memory (`clear`) before releasing them. Connector operational state
  (`state.json`, `key.pem`) and control-plane logs (`daemon.log`) are persisted
  normally.
- `--json` is supported by `version`, `connect`, `start`, `stop`, `restart`,
  `install`, `uninstall`, `remove`, `list`, `status` and `doctor`, and emits a
  single JSON object on stdout. Failures use the unified envelope
  `{"ok":false,"error":{"code","message","retryable","hint"}}` and keep exit
  code 1/75; `connect --json` requires `--daemon` or `--pair-only`. `logs` stays
  a plain line stream. Every command schema is defined in
  [docs/cli-json-contract.md](docs/cli-json-contract.md).
- `list --check` probes the relay health and upstream of every instance
  concurrently; `status --check` does the same for one instance. Alongside the
  legacy `relayReachable`, `upstreamOk` and `upstreamDetail` fields, a completed
  probe carries structured `upstreamProbe`: `state` (`ready`, `starting`,
  `unreachable`, `auth_required`, `error`), `reason`, `engine` (`vllm`,
  `sglang`, `ollama`, `lmstudio`, `openai_compatible`, `unknown`), `models`,
  `latencyMs`, `endpoint`, HTTP `status`, `detail` and `checkedAt`.
  `upstreamOk` remains `true` iff `state` is `ready`. `doctor --json` embeds the
  same object. See [docs/cli-json-contract.md](docs/cli-json-contract.md).
- Exit codes: 0 normal stop, 1 permanent failure (revoked, pairing rejected,
  bad flags), 75 retryable startup failure.

### Pairing

1. Parse `--token` (`proto.ParseToken`). Generate the ECDSA P-256 key in memory,
   build a CSR (subject CN = connectId; the relay uses only the verified key).
2. `POST <server>/v1/pair` with `proto.PairRequest`. Verify the issued
   certificate, then atomically write `key.pem` and `state.json` (failed pairing
   leaves no orphan key or state files). 401 `PAIRING_INVALID`/`PAIRING_EXPIRED`
   → exit 1 with a message telling the user to obtain a new command from the
   management client.
3. Print: connectId, fingerprint, upstream check result.

### Sessions

Keep `--sessions` WebSocket sessions to `<server>/v1/connect` (http(s) URL;
`HTTPS_PROXY`/`NO_PROXY` honoured for this connection only). Reconnect each
one independently with exponential backoff 1 s → 30 s, ±20 % jitter. On 409
wait at least 10 s. On 401 `REVOKED` stop everything and exit 1. On 401
`CERT_INVALID` try one renewal, then exit 1 if it fails. On `GoAway` open a
replacement session at once and let the old one finish its streams.

Renew when less than 10 days of validity remain (check hourly and at start):
`POST <server>/v1/renew` with `proto.RenewRequest`; rewrite state.

### Data plane

Each accepted yamux stream is a server-side TLS connection (TLS 1.3, the leaf
certificate, ALPN `http/1.1`) handed to one `http.Server`.

For every request:

1. `X-Tunnel-Ticket` must verify (`proto.VerifyTicket`) against the stored
   ticket public key, the connector's own tenantId and connectId; else 401
   `TICKET_INVALID`.
2. `/.tunnel/v1/resume` and `/.tunnel/v1/cancel` are handled here (below).
3. Unless `--allow-admin-paths`, refuse with 403 `PATH_BLOCKED`:
   Ollama `/api/pull`, `/api/push`, `/api/delete`, `/api/create`, `/api/copy`,
   `/api/blobs/…`; SGLang `/update_weights…`, `/flush_cache`,
   `/start_profile`, `/stop_profile`; vLLM `/sleep`, `/wake_up`,
   `/reset_prefix_cache`, `/collective_rpc`.
4. Concurrency gate: at most `--max-concurrency` upstream requests; wait up
   to `--queue-timeout`, then 429 `BUSY` with `Retry-After: 5`.
5. Forward: same method, path, query and body to the upstream base URL
   (path appended to the upstream URL's path); `Host` = upstream host:port;
   drop hop-by-hop headers and every `X-Tunnel-*` header; keep
   `Authorization` and all others. Transport: `Proxy: nil`,
   `DisableCompression: true` (bytes pass through untouched), no response
   header timeout, redirects not followed. The upstream request's context is
   **not** the client connection's: a broken client connection does not
   cancel it. Unreachable upstream → 502 `UPSTREAM_UNREACHABLE`.
6. Response: copy status and headers (minus hop-by-hop), add
   `X-Tunnel-Resumable: 1`, then copy the body, flushing after every read.
   Every body byte is also appended to the request's resume buffer.

### Resume and cancel

The connector keeps, per request id (`rid` of the ticket): the upstream
cancel func, the response body bytes so far, whether the body is complete,
and whether a client is attached.

- When the client connection breaks before the body completes, keep reading
  the upstream into the buffer. If nobody resumes within `--resume-window`,
  cancel the upstream and drop the entry. If the per-request or total buffer
  limit is exceeded while detached, cancel the upstream and drop the entry.
- Keep completed, resumable bodies until the detach window ends. The relay
  may have missed the last write or terminal chunk when the link broke.
- `GET /.tunnel/v1/resume` with the original request's ticket (re-signed by
  the relay, same `rid`) and `X-Tunnel-Offset: <n>`: unknown rid, offset
  greater than the buffered length → 410 `RESUME_UNAVAILABLE`. Otherwise 200
  with `X-Tunnel-Resumed: 1`, body = buffer from `n`, then the live remainder.
  The status and headers of the original response are not repeated.
- `POST /.tunnel/v1/cancel` with the request's ticket → cancel the upstream,
  drop the entry, 204 (also 204 when unknown).

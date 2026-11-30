# Model tunnel contract

Private inference services (vLLM, Ollama, SGLang…) inside a customer network
reach the platform through an outbound tunnel. Three programs take part:

| Program | Where | Role |
| --- | --- | --- |
| **relay** (`cmd/inferlink-relay`) | our cluster, ≥2 replicas | Accepts connector sessions; routes the platform's TLS byte streams to the right connector by SNI. Never decrypts. |
| **connector** (`cmd/inferlink`) | customer network | Holds the sessions, terminates the end-to-end TLS, verifies call tickets, forwards to one upstream, gates concurrency, buffers responses for resume. |
| **callers** | platform runtime, Admin server | Sign call tickets, open TLS to `<connectId>.<domain>` through the relay, resume broken responses. |

Admin also issues connector certificates with the platform CA.

Go types and checks for everything below live in `internal/proto`.
`internal/proto/testdata/vectors.json` pins the byte-level encodings; the
TypeScript implementations must test against it.

## One tunnel = one upstream

A tunnel is created in Admin with a name and an upstream URL
(`http://10.0.3.12:8000`). Its id (`connectId`) is 12 chars `[a-z0-9]`. One
connector process serves one tunnel; one tunnel can back several own-model
channels (different upstream API keys). Only one connector **instance** per
connectId may be online at a time.

## Deployment configuration

| Variable | Used by | Meaning |
| --- | --- | --- |
| `MODEL_TUNNEL_DOMAIN` | relay, callers, Admin | Tunnel hostname suffix, e.g. `tunnel.example.com`. Tunnel host = `<connectId>.<domain>`. Never resolved through DNS by callers. |
| `MODEL_TUNNEL_CA_CERT` | relay, callers, Admin | PEM of the platform CA (`\n` may be literal backslash-n in env files). |
| `MODEL_TUNNEL_CA_KEY` | Admin only | PEM PKCS#8 of the CA key. |
| `MODEL_TUNNEL_TICKET_PRIVATE_KEY` | callers, Admin | PEM PKCS#8 Ed25519. Admin derives the public key for connectors. |
| `MODEL_TUNNEL_RELAY_ADDR` | callers, Admin | `host:port` of the relay data listener (`:9443`), cluster-internal. |
| `MODEL_TUNNEL_RELAY_API` | Admin (and callers for status) | Base URL of the relay internal API (`http://…:9080`). |
| `MODEL_TUNNEL_SERVICE_TOKEN` | relay, Admin | Bearer token both ways between relay and Admin. |
| `MODEL_TUNNEL_SERVER_URL` | Admin | Public URL connectors dial, printed in the command as `--server`, e.g. `https://connect.example.com`. |
| `ADMIN_INTERNAL_URL` | relay | Base URL of Admin for pairing, e.g. `http://admin:3000`. |

`cmd/tunnel-keygen` prints a fresh set of the secrets.

## Relay

### Listeners

| Port (default) | Exposure | Purpose |
| --- | --- | --- |
| `:8443` public | ingress (L7 with WebSocket) or direct TLS (`--tls-cert`/`--tls-key`) | `GET /v1/connect`, `POST /v1/pair`, `POST /v1/renew`, `GET /healthz` |
| `:9443` data | ClusterIP | Raw TCP from callers; route by SNI |
| `:9444` peer | pod network | Raw TCP from other relay replicas; local sessions only, never forwarded again |
| `:9080` internal | ClusterIP | `GET /internal/v1/status`, `POST /internal/v1/revoke`, `GET /healthz` |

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
| chain to `MODEL_TUNNEL_CA_CERT`, validity, ClientAuth, SANs (`proto.VerifyTunnelCert`) | 401 `CERT_INVALID` |
| timestamp within ±120 s | 401 `CLOCK_SKEW` |
| signature | 401 `SIGNATURE_INVALID` |
| `mt:revoked:<connectId>` exists | 401 `REVOKED` |
| another live instance (Redis) | 409 `CONFLICT` |

After the upgrade the **relay is the yamux client** (opens streams), the
**connector is the yamux server** (accepts streams). yamux config on both
sides: `KeepAliveInterval` 15 s, `ConnectionWriteTimeout` 30 s,
`MaxStreamWindowSize` 1 MiB, `AcceptBacklog` 256, logger off.

### Registry (Redis)

- `mt:conn:<connectId>`: hash, field `<this replica's peer addr host:port>`,
  value `<instance>|<connectedAtUnix>|<lastSeenUnix>`. Each replica rewrites
  its own field every 10 s while it holds at least one session for the id,
  sets `EXPIRE` 60 s on the key, and deletes its field when its last session
  for the id closes. Readers ignore (and may `HDEL`) values with
  `lastSeen` older than 30 s.
- Conflict: when a session arrives, any non-stale value with a different
  instance means 409. Several sessions of the **same** instance on one or more
  replicas are normal (connectors keep 2).
- `mt:revoked:<connectId>`: string, set by `POST /internal/v1/revoke` with the
  given TTL; the handler also `PUBLISH mt:revoke <connectId>`. Every replica
  subscribes and closes its sessions for that id.

### Data path (`:9443` and `:9444`)

1. Read the TLS ClientHello (≤16 KiB, 5 s deadline) without consuming it; take
   SNI. It must be `<connectId>.<MODEL_TUNNEL_DOMAIN>`; otherwise close.
2. `:9443`: if this replica has a session for the id (and is not draining),
   use it; else pick a non-stale replica from `mt:conn:<id>` (not self) and
   dial its peer address; else close. `:9444`: local sessions only.
3. Open a yamux stream (or the peer TCP connection), write the buffered
   ClientHello bytes, then copy both directions until either side closes.
   Choose among several local sessions of the id round-robin.

The relay writes nothing of its own into the stream and keeps no per-request
state. A caller whose connection is closed before the TLS handshake completes
treats the tunnel as offline (see callers).

### Pair and renew (`POST /v1/pair`, `POST /v1/renew`)

Body ≤64 KiB. Forward unchanged to `ADMIN_INTERNAL_URL` +
`/api/internal/model-tunnel/pair` (or `/renew`) with
`Authorization: Bearer <MODEL_TUNNEL_SERVICE_TOKEN>`, timeout 15 s; return
Admin's status and body unchanged. Admin unreachable → 502
`SERVICE_UNAVAILABLE`.

### Internal API (`:9080`, `Authorization: Bearer <service token>`)

- `GET /internal/v1/status?id=<connectId>&id=…` (≤100 ids) →
  `{"tunnels":{"<id>":{"online":true,"sessions":2,"connectedAt":"<RFC3339>"}}}`
  from Redis (non-stale fields only; `sessions` = number of replica fields).
- `POST /internal/v1/revoke` `{"connectId":"…","ttlSeconds":2592000}` → 204.

### Draining (SIGTERM)

1. Delete this replica's fields from every `mt:conn:*` it owns, stop
   accepting on `:8443`, send yamux `GoAway` on every session (connectors then
   open replacement sessions through the load balancer).
2. Keep `:9443`/`:9444` open: new connections go to other replicas first and
   fall back to a local session only when no other replica has the id.
3. Exit when no stream is open, or after `--drain-timeout` (default 3600 s).

## Connector

### Command line

```
inferlink connect --server <url> --token <code> --upstream <url> [flags]
inferlink run [--state-dir <dir>] [flags]
inferlink install [--state-dir <dir>]     # writes and enables a systemd unit running `run`
inferlink status [--state-dir <dir>]
```

- `connect` pairs when the state dir has no identity, otherwise reuses it
  (the token is ignored when its connectId equals the stored one; a different
  connectId is an error that names `--state-dir`). `--server` and
  `--upstream` given on the command line replace the stored values. Then it
  runs like `run`.
- State dir: `--state-dir`, default `/var/lib/inferlink` for root,
  else `$XDG_STATE_HOME/inferlink` (`~/.local/state/…`). Files, all
  0600, written to a temp file and renamed: `state.json`, `key.pem` (PKCS#8
  ECDSA P-256), `connector.lock` (flock held for the process lifetime; a
  second process on the same dir exits with an error).
- `state.json`: `{"version":1,"connectId","tenantId","server","upstream",
  "certificate" (PEM),"caCertificate" (PEM),"ticketPublicKey" (PEM),
  "domain","fingerprint"}`.
- Flags (with defaults): `--sessions 2`, `--max-concurrency 32`,
  `--queue-timeout 30s`, `--resume-window 60s`, `--resume-buffer 16MiB`
  (per request), `--resume-buffer-total 512MiB`, `--ca-file` (extra roots for
  the server's TLS), `--upstream-ca-file` (roots for an https upstream),
  `--allow-admin-paths` (off).
- Exit codes: 0 normal stop, 1 permanent failure (revoked, pairing rejected,
  bad flags), 75 retryable startup failure.

### Pairing

1. Parse `--token` (`proto.ParseToken`). Generate the ECDSA P-256 key, build a
   CSR (subject CN = connectId; Admin ignores everything but the key).
2. `POST <server>/v1/pair` with `proto.PairRequest`. Success → write state.
   401 `PAIRING_INVALID`/`PAIRING_EXPIRED` → exit 1 with a message telling
   the user to generate a new command in Admin.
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
- When the body completes while a client is attached, drop the entry. When it
  completes while detached, keep it until the window ends.
- `GET /.tunnel/v1/resume` with the original request's ticket (re-signed by
  the caller, same `rid`) and `X-Tunnel-Offset: <n>`: unknown rid, offset
  greater than the buffered length → 410 `RESUME_UNAVAILABLE`. Otherwise 200
  with `X-Tunnel-Resumed: 1`, body = buffer from `n`, then the live remainder.
  The status and headers of the original response are not repeated.
- `POST /.tunnel/v1/cancel` with the request's ticket → cancel the upstream,
  drop the entry, 204 (also 204 when unknown).

## Callers (platform runtime, Admin)

### Opening a connection

Connect TCP to `MODEL_TUNNEL_RELAY_ADDR` and start TLS with
`servername = <connectId>.<MODEL_TUNNEL_DOMAIN>`, `ca = MODEL_TUNNEL_CA_CERT`,
ALPN `http/1.1`. The URL used by the HTTP client is
`https://<connectId>.<MODEL_TUNNEL_DOMAIN><basePath>`; with undici this is an
`Agent` whose `connect` option is a function that dials the relay address
instead of resolving the hostname.

### Ticket

`X-Tunnel-Ticket` on every request, a fresh `rid` (UUID) per logical
request, `iat` = now, `exp` = now + 300. Encoding (must match
`vectors.json` byte for byte): payload JSON keys in the order
`tid,cid,rid,iat,exp`, no spaces; `v1.` + base64url(payload) + `.` +
base64url(Ed25519 signature over the ASCII of `v1.<base64url(payload)>`),
base64url without padding.

### Resume (platform runtime)

Count body bytes delivered. When reading the body fails (not because the
caller aborted) and the response carried `X-Tunnel-Resumable: 1`: request
`GET /.tunnel/v1/resume` with a fresh ticket for the same `rid` and
`X-Tunnel-Offset: <count>`, on a new connection, and continue the body from
it. Retry with backoff 0.5 s, 1 s, 2 s, 4 s, 8 s (stop once 60 s passed since
the break). 410 or retries exhausted → the body errors.

### Cancel

When the caller aborts (user pressed stop), send
`POST /.tunnel/v1/cancel` with a ticket for the same `rid`, fire and forget.

### Offline

When the connection closes before the TLS handshake completes, the tunnel is
offline (the relay has no session). Surface it as the channel being
unavailable; never fall back to another channel.

## Admin pairing endpoints

`POST /api/internal/model-tunnel/pair` and `/renew`, tenantless internal
routes, `Authorization: Bearer <MODEL_TUNNEL_SERVICE_TOKEN>` (constant-time
compare). Bodies are `proto.PairRequest` / `proto.RenewRequest`; success is
200 `proto.IssueResponse`; errors use the envelope.

- Pair: open tenant `tenantId`, read `runtime_configs.model_tunnels`, find
  `connectId`, require `pairing` present and not expired, recompute
  `HMAC-SHA256(hex-decoded pairing.keyHex, csrDER)` and compare in constant
  time. Then issue the certificate, set `fingerprint`, `pairedAt`, clear
  `pairing`.
- Renew: parse the current leaf; verify it chains to the CA (allow it to be
  expired less than 30 days ago); read tenantId/connectId from it; verify the
  ECDSA signature over `RenewMessage` with the leaf key and the timestamp
  (±120 s); the tunnel must still exist with the same `fingerprint`, and the
  CSR key must equal the leaf key. Then issue a new certificate.
- Issue: `proto` certificate rules (DNS SAN `<cid>.<domain>`, URI SAN
  `urn:inferlink:tenant:<tenantId>`, ServerAuth+ClientAuth, 30 days,
  random 128-bit serial).

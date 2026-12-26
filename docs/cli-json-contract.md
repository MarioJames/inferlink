# inferlink CLI JSON Contract (v1)

This contract governs all `--json` outputs of `inferlink` CLI (consumed by both Agents and `inferlink-desktop`).

## Version

`JSONContractVersion = 1`

## Language

JSON output does not depend on `INFERLINK_LANG` or the locale. Human-readable
fields such as `message`, `hint` and `detail` stay in Simplified Chinese.

## Unified Error Envelope

When `--json` is passed and any command fails:
- Exit code remains unchanged (`1` for permanent/user error, `75` for retryable startup error).
- `stdout` receives a single JSON object (no mixed plain-text logs on `stdout` or `stderr` that corrupt parsing):

```json
{
  "ok": false,
  "error": {
    "code": "UNPAIR_FAILED",
    "message": "通知中继解绑失败：中继返回 HTTP 401 (CERT_INVALID)",
    "retryable": false,
    "hint": "证书可能已过期超过 30 天，可加 --local-only 仅清理本地状态"
  }
}
```

Standard error codes:
- `INVALID_ARGS`
- `NOT_FOUND`
- `ALREADY_RUNNING`
- `PAIRING_REJECTED`
- `UNPAIR_FAILED`
- `REVOKED`
- `CERT_INVALID`
- `SYSTEMD_FAILED`
- `COMMAND_FAILED`

## Structured Upstream Probe (`upstreamProbe`)

Embedded as `upstreamProbe` (omitempty) in `InstanceStatus` (for `list --check --json` and `status --check --json`) and `DoctorReport` (for `doctor --json`):

```json
{
  "state": "ready",
  "reason": "ok",
  "engine": "vllm",
  "models": ["Qwen/Qwen2.5-72B-Instruct"],
  "latencyMs": 12,
  "endpoint": "/v1/models",
  "status": 200,
  "detail": "http://127.0.0.1:8000  GET /v1/models 200（1 个模型）",
  "checkedAt": "2026-12-06T17:15:02+08:00"
}
```

Allowed `state` values:
- `ready`: HTTP 2xx from `/v1/models` or `/api/tags`.
- `starting`: port reachable but HTTP 502/503 or probe timeout (`context.DeadlineExceeded` / `net.Error.Timeout()`).
- `unreachable`: connection refused (`ECONNREFUSED`), no route, or DNS failure.
- `auth_required`: HTTP 401/403 (service is alive, probe lacks upstream API key).
- `error`: other HTTP non-2xx or invalid URL / transport error.

Allowed `reason` values:
- `ok`, `connection_refused`, `timeout`, `http_502`, `http_503`, `http_401`, `http_403`, `http_status`, `invalid_url`, `network_error`.

Allowed `engine` values (when `state == "ready"`):
- `vllm`, `sglang`, `ollama`, `lmstudio`, `openai_compatible`, `unknown`.

Backward compatibility:
- `upstreamOk` remains `true` iff `state == "ready"`, preserving all existing callers.

## Command JSON Schemas

### `inferlink version --json`
```json
{
  "ok": true,
  "version": "dev",
  "commit": "none",
  "buildDate": "unknown",
  "os": "linux",
  "arch": "amd64",
  "goVersion": "go1.26.0",
  "jsonContractVersion": 1
}
```

### `inferlink list [--check] --json`
Returns JSON array `[]InstanceStatus` (empty `[]` when no instances exist). When `--check` is set, probes all instances concurrently and populates `relayReachable`, `upstreamOk`, `upstreamDetail`, `upstreamProbe`.

### `inferlink status [target] [--check] --json`
Returns `InstanceStatus` object (or `{"paired":false}` when unpaired and no target given).

### `inferlink doctor [target] --json`
Returns `DoctorReport` object with optional `upstreamProbe`. Exit code `1` when `!ok` (still outputs full JSON report on stdout).

### `inferlink connect ... [--daemon | --pair-only] [--token-stdin] --json`
Note: `--json` requires `--daemon` or `--pair-only` (foreground streaming mode does not emit a single JSON object).
```json
{
  "ok": true,
  "connectId": "6g6s4i8m1uzn",
  "name": "local-vllm",
  "domain": "6g6s4i8m1uzn.124.174.70.107.sslip.io",
  "server": "https://124.174.70.107/inferlink",
  "upstream": "http://127.0.0.1:8000",
  "fingerprint": "SHA256:...",
  "stateDir": "/home/mocha/.local/state/inferlink/tunnels/6g6s4i8m1uzn",
  "running": true,
  "pid": 511635,
  "sessionsReady": 2,
  "sessionsTarget": 2,
  "logFile": "/home/mocha/.local/state/inferlink/tunnels/6g6s4i8m1uzn/daemon.log"
}
```

### `inferlink start|stop|restart [target | --all] --json`
```json
{
  "ok": true,
  "action": "restart",
  "results": [
    {
      "connectId": "6g6s4i8m1uzn",
      "name": "",
      "stateDir": "/home/mocha/.local/state/inferlink/tunnels/6g6s4i8m1uzn",
      "status": "started",
      "pid": 511635,
      "sessionsReady": 2,
      "sessionsTarget": 2,
      "unit": "",
      "message": "已在后台启动"
    }
  ]
}
```
If any item fails, top-level `ok` is `false`, exit code is `1`, and failed item includes `"error": {"code": "...", "message": "..."}`.

### `inferlink install [target] --json`
```json
{
  "ok": true,
  "connectId": "6g6s4i8m1uzn",
  "stateDir": "...",
  "unit": "inferlink-6g6s4i8m1uzn.service",
  "unitPath": "/home/mocha/.config/systemd/user/inferlink-6g6s4i8m1uzn.service",
  "enabled": true
}
```

### `inferlink uninstall [target] [--purge] [--local-only] --json`
```json
{
  "ok": true,
  "connectId": "6g6s4i8m1uzn",
  "stateDir": "...",
  "unit": "inferlink-6g6s4i8m1uzn.service",
  "unitPath": "...",
  "removedUnit": true,
  "purged": false,
  "remoteUnpaired": false
}
```

### `inferlink remove [target] [--local-only] --json`
```json
{
  "ok": true,
  "connectId": "6g6s4i8m1uzn",
  "stateDir": "...",
  "remoteUnpaired": true,
  "localOnly": false,
  "removed": true
}
```
If remote unpair fails (without `--local-only`), returns unified error envelope with `code: "UNPAIR_FAILED"` and `hint`.

### `inferlink logs [target] [-n <N>] [-f]`
Plain line-oriented log stream on stdout; desktop attaches directly to stdout pipe.

# inferlink

Connects inference services inside a private network (vLLM, Ollama, SGLang, any
OpenAI-compatible server) to a platform in the cloud, without opening any inbound
port. The connector dials out; TLS is end to end between the platform and the
connector, so the relay only sees the hostname and ciphertext.

| Binary | Runs in | Role |
|---|---|---|
| `inferlink` | customer network | Pairs once, keeps outbound sessions, terminates TLS, verifies call tickets, forwards to one upstream, buffers responses for resume. |
| `inferlink-relay` | platform cluster | Accepts connector sessions and routes callers' TLS streams to them by SNI. Stateless apart from a Redis registry. |
| `inferlink-keygen` | operator | Generates the platform CA, the ticket signing key and the relay service token. |

```sh
go build -o bin/ ./cmd/...
inferlink connect --server https://connect.example.com --token <pairing code> --upstream http://127.0.0.1:8000
```

The wire contract shared with the platform-side callers is in [CONTRACT.md](CONTRACT.md).

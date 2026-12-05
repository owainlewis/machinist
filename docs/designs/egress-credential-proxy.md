# Host-Side Egress and Credential-Injection Proxy for Docker Runners

*   **Author:** Owain Lewis
*   **Status:** Proposed
*   **Date:** 2026-12-02
*   **Related Docs:** [Runners](../runners.md), [Credentials](../credentials.md), [Security](../../SECURITY.md), [Architecture](../../ARCHITECTURE.md)

--------------------------------------------------------------------------------

## Overview

Machinist's Docker runner (`internal/dockerrunner`) isolates each job inside an ephemeral,
hardened container with optional gVisor (`runtime: runsc`) syscall isolation. Two security
gaps remain on Linux VMs today:

1. **Secrets live inside the sandbox.** `dockerrunner.Connector.BuildRunArgs` passes raw
   `GH_TOKEN`, `ANTHROPIC_API_KEY`, `CLAUDE_CODE_OAUTH_TOKEN`, `OPENAI_API_KEY`, and any
   configured `env` values into the container environment. As [SECURITY.md](../../SECURITY.md)
   notes, a prompt injection or poisoned dependency can read those values directly from
   `os.Environ()` or `/proc/self/environ`.
2. **Docker egress is open by default.** Unlike `kuberunner` (which enforces `NetworkPolicy`
   and an allowlist HTTP `CONNECT` proxy), `dockerrunner` leaves `network:` and `proxy_url:`
   empty unless an operator manually wires an internal Docker bridge and runs a separate proxy.

This design adds an embedded, host-side **egress and credential-injection proxy**
(`internal/egressproxy`) managed by `machinist runner start` on Linux Docker runners. When
enabled, containers attach to a Machinist-managed `--internal` Docker bridge with no direct
internet route, authenticate per run to the host proxy, receive only per-run placeholder
tokens in their environment, and never hold raw model API keys or GitHub tokens.

--------------------------------------------------------------------------------

## Goals and Non-Goals

### Goals

- **Zero raw secrets in the sandbox:** Keep `GH_TOKEN`, `ANTHROPIC_API_KEY`,
  `CLAUDE_CODE_OAUTH_TOKEN`, `OPENAI_API_KEY`, `GEMINI_API_KEY`, and `GOOGLE_API_KEY`
  exclusively in the host runner process memory.
- **Default-deny egress with zero extra containers:** Automatically manage one `--internal`
  Docker bridge (`machinist-egress`, `enable_icc=false`, IPv6 disabled) and an embedded host
  proxy inside `machinist runner start`.
- **Per-run isolation across concurrent slots:** Require per-run `Proxy-Authorization` so
  Run A cannot use Run B's GitHub App token or secrets when `slots > 1`.
- **Zero changes to agent CLIs:** Support `claude`, `codex`, `git`, `gh`, and
  `machinist merge` without breaking `GH_HOST=github.com` or custom agent wrappers.
- **Selective TLS termination only where needed:** Keep package registries and unauthenticated
  hosts as opaque TCP `CONNECT` tunnels; terminate TLS only for hosts with active credential
  injection rules for that run.
- **Fail closed:** Reject unclassified `env` variables, invalid bridge state, or missing CA
  mounts rather than silently passing raw secrets or open networking.

### Non-Goals

- **Interactive subscription logins (`login: true`):** Docker runners already forbid
  `login: true` (`internal/config/runner.go`). Proxying interactive browser logins is out of
  scope. Headless `CLAUDE_CODE_OAUTH_TOKEN` (`docs/credentials.md`) *is* supported because it
  authenticates via a standard `Authorization: Bearer` header on `api.anthropic.com`.
- **Stopping exfiltration through allowed APIs:** An agent allowed to push to its assigned
  repository or call `api.anthropic.com` can still transmit workspace content over those
  legitimate channels. This proxy stops *credential theft* and *arbitrary outbound exfiltration*.
- **Repository scoping for broad PATs:** Because `api.github.com` (used by `gh` and
  `machinist merge`) cannot safely restrict arbitrary REST/GraphQL endpoints without breaking
  CLI workflows, repository isolation continues to rely on Machinist's short-lived,
  single-repository **GitHub App** tokens ([SECURITY.md](../../SECURITY.md)).
- **macOS network enforcement:** Docker Desktop on macOS runs inside a Linux VM where a macOS
  host process cannot bind to a Docker `--internal` bridge gateway. Managed egress requires
  Linux; macOS runners continue to use `egress.enabled: false` (with optional external
  `docker.proxy_url`) or local microVMs.
- **Custom secret DSL in Phase 1:** Operators do not configure arbitrary header-injection
  rules in YAML yet (Linear tokens stay on the control plane per `SECURITY.md`). Add a custom
  secret schema only when a real runner-side secret beyond the built-in providers appears.
- **Kubernetes convergence in Phase 1:** `internal/kuberunner/proxy.go` (106 lines) stays
  unchanged in Phase 1 so Kubernetes egress policy and `defaultAllowedHosts` are not altered
  silently. Unify `kuberunner` onto `internal/egressproxy` in a follow-up spec when Kubernetes
  Jobs adopt credential injection.
- **Non-HTTP(S) protocols (SSH, raw TCP, UDP):** `internal/githubauth` already rewrites
  `git@github.com:` and `ssh://git@github.com/` to HTTPS.

--------------------------------------------------------------------------------

## Design Alternatives Considered

### Selective TLS MITM vs `*_BASE_URL` Plain-HTTP Reverse Proxy

A plain-HTTP reverse proxy (`ANTHROPIC_BASE_URL`, `OPENAI_BASE_URL`, and git `insteadOf`)
avoids an ephemeral CA and TLS termination, but leaves two gaps:
1. `gh` CLI (`gh pr create`, `gh pr view`, `gh pr comment`, `gh pr checks`, invoked by
   presets and `machinist merge`) requires HTTPS for `github.com` / `api.github.com` and
   cannot be redirected to a plain-HTTP reverse proxy without breaking `GH_HOST=github.com`.
   That leaves `GH_TOKEN` inside the container.
2. Any agent harness or SDK without a base-URL override (or calling `api.github.com` directly)
   cannot have its credentials hidden.

**Decision:** Use **selective TLS MITM** for hosts with active injection rules (2 to 5 hosts
per run) and opaque pass-through `CONNECT` for every other allowed host.

**Empirical compatibility gate (Slice 1):** Before wiring Slice 3, verify inside the shipped
`deploy/kubernetes/runner.Dockerfile` image (`node:22.22.2-bookworm-slim`) that `claude`,
`codex` (`@openai/codex`), `gh`, and `git` trust the mounted ephemeral CA via standard env
vars. Specifically, if the Rust `codex` binary is compiled with hardcoded `webpki-roots` and
ignores `SSL_CERT_FILE`, fall back to a plain-HTTP `OPENAI_BASE_URL` route on the same host
proxy listener for `codex` alone while keeping selective TLS MITM for `claude`, `git`, and
`gh`.

### `--internal` Bridge vs `--network=none` + Unix Socket

With `--network=none`, a container could reach a host proxy over a bind-mounted Unix domain
socket. However, gVisor (`runsc`) disables host Unix domain socket connections by default
unless `--host-uds=open` is added to `/etc/docker/daemon.json`, breaking Machinist's
single-line `runtime: runsc` setup and requiring an extra in-container TCP-to-UDS bridge.

**Decision:** Use a Machinist-managed Docker `--internal` bridge (`enable_icc=false`, IPv6
disabled) on Linux. It works out of the box with both `runc` and `runsc`, removes the
container's default route to the internet and cloud metadata, and lets `machinist runner start`
bind its Go HTTP proxy directly to the bridge gateway IP.

--------------------------------------------------------------------------------

## Threat Model & Security Invariants

| Threat | Mitigation |
| --- | --- |
| Prompt injection / poisoned dep reads `os.Environ()` or `/proc/self/environ` | Container receives only per-run placeholder tokens; real keys stay in host RAM. |
| Unclassified secret env var leaks raw in `docker.env` / `env` | When `egress.enabled: true`, startup fails closed on any env var not matching a built-in secret profile unless explicitly listed in `passthrough_env`. |
| Agent sends requests to arbitrary internet hosts | `--internal` Docker bridge has no default route; proxy enforces exact-match default-deny host allowlist (`403`). |
| Cross-origin redirect leaks injected credential | `httputil.ReverseProxy` calls `http.Transport.RoundTrip` directly and never follows `3xx` redirects; redirect responses return verbatim to the container. |
| `CONNECT api.anthropic.com:443` with inner `Host: attacker.com` or absolute-form URI | Proxy verifies port-normalized inner `Host` matches `CONNECT` host (`400` on mismatch) and unconditionally rewrites `out.URL.Scheme`, `out.URL.Host`, and `out.Host` to the validated target host. |
| Hop-by-hop header smuggling or duplicate auth headers | Uses `ReverseProxy.Rewrite` (strips hop-by-hop headers, does not forward `X-Forwarded-*`), inspects all values via `req.Header.Values`, and rejects duplicate auth headers (`400`). |
| Run A impersonates Run B on a multi-slot runner (`slots > 1`) | Every run registers a unique 256-bit `Proxy-Authorization` secret bound to its `RunID` and exact credentials. |
| Cancelled container keeps using credentials over an open keep-alive tunnel | `Session` owns a cancellable context and active-connection set; `Unregister(runID)` cancels the context, forcibly closes all tunnels for that run, and inner MITM requests re-check liveness. |
| Hostile container exhausts host FDs via `CONNECT` flood | Per-session concurrent tunnel cap (default `64`) plus strict `ReadHeaderTimeout`, `IdleTimeout`, and `MaxHeaderBytes` on the inner MITM `http.Server`. |
| Container reaches cloud metadata (`169.254.169.254`), loopback, NAT64, or LAN/VPC | `--internal` bridge blocks direct routing; proxy validates every resolved IP with hardened `PublicAddress()` (including NAT64 `64:ff9b::/96`, `64:ff9b:1::/48`, Teredo, 6to4, discard) and dials validated IPs directly in `DialContext`. |
| Container-to-container lateral movement on shared bridge | Bridge created with `com.docker.network.bridge.enable_icc=false`. |
| Container reaches `0.0.0.0`-bound host services via bridge gateway | Proxy binds strictly to the validated IPv4 bridge gateway IP on a fixed default port (`3128`), IPv6 is disabled on the bridge, and `docs/runners.md` documents the deterministic `nftables` `input` rule for interface `machinist-egress`. |
| Secret leaked in proxy logs or error bodies | Real secrets and query strings are never logged; custom `ReverseProxy.ErrorHandler` returns generic `502 Bad Gateway` without upstream error strings or IPs. |

--------------------------------------------------------------------------------

## Architecture

```mermaid
flowchart LR
    subgraph Host["Linux Host (machinist runner start)"]
        Daemon["Runner Daemon\n(holds real GH_TOKEN + API keys in RAM)"]
        Proxy["internal/egressproxy\n(bound to machinist-egress gateway IP:3128)"]
        CA["Ephemeral Root CA\n(key in RAM only)"]
        Daemon -->|Register / Unregister session| Proxy
        CA --> Proxy
    end

    subgraph Net["Docker --internal bridge: machinist-egress (enable_icc=false, IPv6 off)"]
        C1["Run A Container (runsc)\nGH_TOKEN=<placeholder A>\nANTHROPIC_API_KEY=<placeholder A>"]
        C2["Run B Container (runsc)\nGH_TOKEN=<placeholder B>\nANTHROPIC_API_KEY=<placeholder B>"]
    end

    C1 -->|"HTTPS_PROXY (run A auth) + /run/machinist/proxy-ca.crt:ro"| Proxy
    C2 -->|"HTTPS_PROXY (run B auth) + /run/machinist/proxy-ca.crt:ro"| Proxy

    Proxy -->|"Opaque CONNECT (no MITM)"| Reg["npm / PyPI / Go proxy / codeload"]
    Proxy -->|"Selective TLS MITM + header swap"| APIs["api.anthropic.com / api.openai.com\ngithub.com / api.github.com"]
```

--------------------------------------------------------------------------------

## Detailed Design

### 1. Package Layout: `internal/egressproxy`

Keep the package compact (3 files matching Machinist's package granularity):

```text
internal/egressproxy/
  ca.go      // Ephemeral ECDSA P-256 root CA + mutex-guarded leaf cert map
  rules.go   // Built-in secret profiles, placeholder generation, header/query rewriters
  proxy.go   // Session registry, PublicAddress + multi-IP dialer, CONNECT + selective MITM handler
```

#### Ephemeral CA (`ca.go`)

- Generated in memory when the proxy starts: ECDSA P-256, 1-year validity (key is RAM-only
  and discarded on restart; long validity prevents silent expiry on long-lived systemd
  daemons), `NotBefore` backdated 5 minutes for clock skew, unique 128-bit random serial,
  `BasicConstraintsValid: true`, `IsCA: true`, `KeyUsageCertSign`, and `SubjectKeyId`.
- Leaf certificates for credentialed hostnames are generated on demand and cached in a simple
  `sync.RWMutex`-protected `map[string]*tls.Certificate` scoped to the CA lifetime (at most
  ~6 distinct hosts can ever be minted). Each leaf sets `DNSNames: []string{host}`,
  `KeyUsageDigitalSignature`, `ExtKeyUsageServerAuth`, `AuthorityKeyId`, `NotBefore` backdated
  5 minutes, and a unique 128-bit serial.
- **Per-run CA cert file (no shared clobbering):** The proxy exposes `CACertPEM() []byte`.
  `dockerrunner.Connector.Execute` writes `proxy-ca.crt` (`0444`, chowned to container UID/GID
  when running as root) inside each run's isolated `work/<runID>/` directory and mounts it
  read-only into the container at `/run/machinist/proxy-ca.crt:ro`. This guarantees
  `machinist runner check` can never overwrite a live daemon's CA cert.

#### In-Container CA Bundle Assembly (`internal/dockerrunner/sandbox.go`)

When `MACHINIST_PROXY_CA_FILE` is set (emitted by `BuildRunArgs` whenever `egress.enabled` is
true), `dockerrunner.Sandbox` executes CA setup **before** `PrepareWorkspace` or any Go TLS
call (ensuring Go's `crypto/x509` `sync.Once` root loader picks up `SSL_CERT_FILE`):

1. Read `MACHINIST_PROXY_CA_FILE` (`/run/machinist/proxy-ca.crt`); fail closed immediately if
   unreadable or empty.
2. Probe standard Linux system CA bundle paths (`/etc/ssl/certs/ca-certificates.crt`,
   `/etc/pki/tls/certs/ca-bundle.crt`, `/etc/ssl/cert.pem`). Fail closed if none exists so
   pass-through TLS hosts cannot silently break.
3. Write the concatenated system bundle + ephemeral CA cert to `/tmp/machinist-ca-bundle.crt`
   (`0444`).
4. Set `os.Setenv("SSL_CERT_FILE", "/tmp/machinist-ca-bundle.crt")` and export into every
   step's environment:
   - `NODE_EXTRA_CA_CERTS=/run/machinist/proxy-ca.crt` (Node.js, `claude`, `npm`)
   - `SSL_CERT_FILE=/tmp/machinist-ca-bundle.crt` (Go, `gh`, `machinist`, OpenSSL, `rustls`)
   - `GIT_SSL_CAINFO=/tmp/machinist-ca-bundle.crt` (`git`)
   - `CURL_CA_BUNDLE=/tmp/machinist-ca-bundle.crt` (`curl`)
   - `REQUESTS_CA_BUNDLE=/tmp/machinist-ca-bundle.crt` (Python `requests`)
   - `PIP_CERT=/tmp/machinist-ca-bundle.crt` (`pip`)

#### Built-In Secret Profiles (`rules.go`)

A secret profile activates for a run **only** when that run has a non-empty real value for
that secret. Inactive hosts remain opaque pass-through `CONNECT` tunnels.

| Env var | Target host(s) | Injection point | Auth behavior |
| --- | --- | --- | --- |
| `GH_TOKEN` / `GITHUB_TOKEN` | `github.com` | `Authorization: Basic` | Unauthenticated requests (e.g. initial Git Smart HTTP `GET /info/refs`, public fetches) pass through untouched. When Basic auth password equals the run's placeholder, swap password for real `GH_TOKEN` while preserving username (`x-access-token`). |
| `GH_TOKEN` / `GITHUB_TOKEN` | `api.github.com`, `uploads.github.com` | `Authorization` | When header is `Bearer <placeholder>` or `token <placeholder>`, preserve scheme and swap for real `GH_TOKEN`. |
| `ANTHROPIC_API_KEY` | `api.anthropic.com` | `x-api-key` | Exact placeholder match swapped for real key. |
| `CLAUDE_CODE_OAUTH_TOKEN` | `api.anthropic.com` | `Authorization` | `Bearer <placeholder>` swapped for `Bearer <real token>`. |
| `OPENAI_API_KEY` | `api.openai.com` | `Authorization` | `Bearer <placeholder>` swapped for `Bearer <real key>`. |
| `GEMINI_API_KEY`, `GOOGLE_API_KEY` | `generativelanguage.googleapis.com` | `x-goog-api-key` header or `?key=` query param | Exact placeholder match in header or `key` query param swapped for real key. |

Placeholder values use random tokens prefixed to satisfy client validation without tripping
GitHub Push Protection secret-scanning regexes (e.g. `machinist-proxy-gh-<rand>`, verified
against `internal/githubauth` and `gh` CLI; provider prefix format used only where a CLI
explicitly validates it).

#### Per-Run Sessions & Teardown (`proxy.go`)

Each active container registers a `Session` before `docker run`:

- Holds `RunID`, 256-bit random `ProxySecret`, `AllowedHosts`, active `Rules`, a cancellable
  `context.Context`, an active-tunnel counter (capped at `64`), and a mutex-guarded set of
  open `net.Conn` handles.
- `defer proxy.Unregister(request.RunID)` removes the session, cancels its context, and
  closes every tracked client and upstream connection immediately so a slow or hung
  `docker rm -f` cannot keep injecting credentials over a keep-alive tunnel.

#### `CONNECT` and Selective MITM Request Handling (`proxy.go`)

Every incoming request to the proxy listener follows this exact pipeline:

1. **Method & auth check:** Always require `Proxy-Authorization: Basic <base64(runID:secret)>`
   checked in constant time against active sessions; reject missing/invalid credentials with
   `407 Proxy Authentication Required` and `Proxy-Authenticate: Basic realm="machinist"`.
   Reject non-`CONNECT` requests with `403 Forbidden`.
2. **Allowlist & port check:** Require `port == "443"`. Normalize `host = strings.ToLower(host)`
   and verify exact membership in `session.AllowedHosts` (`403` otherwise). Enforce the
   per-session concurrent tunnel cap (`429 Too Many Requests` if exceeded).
3. **DNS resolution & SSRF validation:** Resolve `host` with a 10s timeout. Verify **every**
   returned IP satisfies hardened `PublicAddress(ip)` (blocking RFC1918, loopback, link-local,
   CGNAT `100.64.0.0/10`, cloud metadata `169.254.169.254`, IPv6 ULA/link-local, NAT64
   `64:ff9b::/96` & `64:ff9b:1::/48`, Teredo `2001::/32`, 6to4 `2002::/16`, discard
   `100::/64`, multicast, and unspecified). Return `403` if any IP is non-public, `502` on DNS
   failure.
4. **Branch on whether `session` has active injection rules for `host`:**
   - **Pass-through (no active rule for `host`):** Dial validated IPs in order until one
     connects (so IPv4-only VMs tolerate AAAA-first DNS responses), return
     `HTTP/1.1 200 Connection Established`, track both connections on the session, and splice
     bytes with a 40-minute deadline.
   - **Selective MITM (active rule(s) for `host`):**
     1. Hijack the client connection and flush `HTTP/1.1 200 Connection Established`.
     2. Wrap the hijacked connection with a `bufferedConn` that drains any buffered bytes from
        `bufio.Reader` before reading from `net.Conn`, then wrap in `tls.Server` with the
        cached leaf cert for `host` and `NextProtos: []string{"http/1.1"}`.
     3. Serve the `tls.Conn` via a single-connection `net.Listener` passed to an `http.Server`
        (`ReadHeaderTimeout: 30s`, `IdleTimeout: 5m`, `MaxHeaderBytes: 64<<10`).
     4. On every inner HTTP request:
        - Re-check that `session.ctx.Err() == nil` (immediately rejects requests on keep-alive
          tunnels after `Unregister`).
        - Verify port-normalized `req.Host` matches `host` case-insensitively (`400` on
          mismatch).
        - Reject duplicate authentication headers via `req.Header.Values` (`400` if >1 value
          for `Authorization`, `x-api-key`, or `x-goog-api-key`).
        - Forward via `httputil.ReverseProxy` using `Rewrite` (never deprecated `Director`):
          force `out.URL.Scheme = "https"`, `out.URL.Host = host`, `out.Host = host`, strip
          `Proxy-Authorization` and `Proxy-Connection`, apply the matching secret swap rule,
          and stream immediately (`FlushInterval: -1` for SSE).
        - Route upstream through a shared proxy-wide `http.Transport` (`ResponseHeaderTimeout:
          10m`) whose `DialContext` resolves, validates every IP with `PublicAddress()`, and
          dials validated IPs in order with `TLSClientConfig.ServerName = host`. When the
          request contains `Upgrade: websocket`, route via a companion HTTP/1.1-only transport
          (`TLSNextProto: map[string]func(...){}`) so WebSocket upgrades are not broken by
          upstream HTTP/2 negotiation.
        - Custom `ErrorHandler` logs only `runID`, `host`, and sanitized error class, and
          writes a generic `502 Bad Gateway` body.

#### Default Allowed Hosts for Docker Egress

Defined as `egressproxy.DefaultAllowedHosts`:
- Model APIs: `api.anthropic.com`, `api.openai.com`, `generativelanguage.googleapis.com`
- GitHub: `github.com`, `api.github.com`, `codeload.github.com`, `uploads.github.com`
- Package registries: `registry.npmjs.org`, `proxy.golang.org`, `sum.golang.org`,
  `storage.googleapis.com`, `pypi.org`, `files.pythonhosted.org`

(OAuth-only domains `chatgpt.com` and `auth.openai.com` are excluded because Docker runners
forbid `login: true`.)

---

### 2. Configuration (`runner.yaml`)

Extend `config.Docker` in `internal/config/docker.go`:

```yaml
docker:
  image: ghcr.io/owainlewis/machinist-runner:latest
  runtime: runsc
  memory: "4g"
  cpus: 2
  pids_limit: 512
  env: [ANTHROPIC_API_KEY, OPENAI_API_KEY]
  egress:
    enabled: true
    listen_port: 3128          # default 3128 for static host firewall rules; 0 for ephemeral
    allowed_hosts:             # exact hostnames appended to DefaultAllowedHosts
      - registry.internal.example
    passthrough_env:           # non-secret env vars allowed into containers raw (e.g. GOFLAGS)
      - NODE_OPTIONS
```

#### Validation Rules (`internal/config/docker.go` & `internal/config/runner.go`)

- When `egress.enabled` is `false` (default): existing `docker.network` / `docker.proxy_url`
  behavior is unchanged. Reject non-empty `egress.allowed_hosts` or `egress.passthrough_env`
  when `egress.enabled` is `false`.
- When `egress.enabled` is `true`:
  - Mutually exclusive with `docker.network` and `docker.proxy_url`.
  - Requires Linux (`runtime.GOOS == "linux"`); fail closed on non-Linux with a clear message.
  - `listen_port`: `0` (ephemeral) or `1..65535`; defaults to `3128` when omitted (`*int` or
    default sentinel so `0` can still be chosen explicitly).
  - `allowed_hosts`: normalized (trimmed, lowercased, deduplicated) and strictly validated as
    DNS hostnames—rejecting wildcards, raw IPv4/IPv6 literals (`netip.ParseAddr` must fail),
    empty labels (`..`), and invalid characters.
  - `passthrough_env`: validated with `environmentName`; must not collide with `GH_TOKEN`,
    `GITHUB_TOKEN`, or any built-in secret profile env var.
  - Every variable in `config.Runner.EffectiveEnv()` (merging top-level `env` and
    `docker.env`) MUST match either a built-in secret profile OR `egress.passthrough_env`.
    Fail startup on any unclassified variable so raw secrets cannot slip through silently.
- At startup, `machinist runner start` logs one summary line showing the bind address,
  allowed-host count, `proxy-injected` env names, and `passthrough` env names (never values).

---

### 3. Docker Bridge, Proxy Lifecycle & `BuildRunArgs`

#### Managed Internal Bridge (`dockerrunner.EnsureEgressNetwork`)

1. Inspect `docker network inspect machinist-egress`.
2. If absent, create it with a deterministic Linux bridge interface name and IPv6 disabled:
   ```sh
   docker network create \
     --driver bridge \
     --internal \
     --ipv6=false \
     --opt com.docker.network.bridge.name=machinist-egress \
     --opt com.docker.network.bridge.enable_icc=false \
     --label machinist.managed-by=machinist \
     machinist-egress
   ```
3. If present, verify `Internal == true`, `EnableIPv6 == false`,
   `Options["com.docker.network.bridge.enable_icc"] == "false"`, and
   `Options["com.docker.network.bridge.name"] == "machinist-egress"`. Fail startup if the
   existing network does not match.
4. Resolve the IPv4 bridge gateway IP:
   - Scan `IPAM.Config` for a non-empty IPv4 `Gateway`.
   - Because some Docker Engine versions omit `IPAM.Config[].Gateway` on `--internal` networks
     even though the kernel bridge interface has an IPv4 address, fall back to inspecting the
     Linux interface `machinist-egress` via `net.InterfaceByName("machinist-egress")` and
     selecting its IPv4 unicast address.
   - Parse with `netip.ParseAddr` and verify `addr.Is4() && !addr.IsUnspecified() && !addr.IsLoopback()`
     before calling `net.Listen("tcp4", net.JoinHostPort(addr.String(), port))`. Never bind
     `0.0.0.0`.

#### Explicit Lifecycle & `runner start` vs `runner check` Isolation

- Add `Close() error` to `agentrunner.Docker` (shuts down the embedded proxy listener and
  closes active sessions).
- In `internal/cli/runner.go`, if `executor` implements `io.Closer`, `defer closer.Close()`
  immediately after `loadRunner` succeeds so both `runner start` (including early `NewDaemon`
  failure) and `runner check` always clean up the proxy socket cleanly.
- `runner check` passes an option forcing `listen_port: 0` (ephemeral port on the
  `machinist-egress` bridge gateway IP) so running `machinist runner check` on a host with a
  live `machinist runner start` daemon bound to `3128` never fails with `EADDRINUSE` and never
  touches the daemon's CA cert (since each run writes its own `work/<runID>/proxy-ca.crt`).

#### `BuildRunArgs` & Container Environment (`internal/dockerrunner/connector.go`)

Refactor `BuildRunArgs` to accept a per-run `RunNetwork` struct (`Network`, `ProxyURL`,
`CACertHostPath`, `PlaceholderEnv`, `SkipRawEnv`):

- Always inject `NO_PROXY=localhost,127.0.0.1,::1` and `no_proxy=localhost,127.0.0.1,::1`
  whenever `ProxyURL != ""` (both managed egress and legacy `docker.proxy_url`) so in-container
  test suites reaching localhost servers are never sent to the proxy.
- Emit `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1` and `DISABLE_AUTOUPDATER=1` whenever
  `ProxyURL != ""`.
- Mount `<work>/<runID>/proxy-ca.crt:/run/machinist/proxy-ca.crt:ro` and set
  `MACHINIST_PROXY_CA_FILE=/run/machinist/proxy-ca.crt`.
- Pass authenticated `HTTP_PROXY` / `HTTPS_PROXY` (and lowercase variants) and placeholder
  tokens via bare `-e KEY` process environment (never argv).
- `ProbeHarnesses` continues running with `--network=none` and zero credentials.

#### End-to-End Verification in `machinist runner check`

When `egress.enabled: true`, `agentrunner.Check` runs two phases:

1. **Network isolation probe (`Docker.CheckEgress`):** Starts a credential-free container on
   `machinist-egress` running `machinist sandbox egress-check` with an ephemeral zero-secret
   proxy session. It proves:
   - Direct TCP to `1.1.1.1:443` and `169.254.169.254:80` fails (parallel 2s dial timeout).
   - Authenticated proxy `CONNECT example.com:443` returns `403`.
2. **Existing `git ls-remote` check:** Runs with the placeholder `GH_TOKEN` and mounted CA
   cert against `https://github.com/<repo>.git`, proving end-to-end MITM CA verification,
   unauthenticated `GET /info/refs` passthrough, `401` challenge handling, and real `GH_TOKEN`
   injection.

#### Host `INPUT` Firewall Guidance (`docs/runners.md`)

Docker `--internal` drops `FORWARD` (no internet/LAN routing), not host `INPUT`. Document the
exact static `nftables` rule in `docs/runners.md` using the deterministic interface name and
default port:

```nft
nft add rule inet filter input iifname "machinist-egress" ct state established,related accept
nft add rule inet filter input iifname "machinist-egress" tcp dport 3128 accept
nft add rule inet filter input iifname "machinist-egress" drop
```

--------------------------------------------------------------------------------

## Rollout Plan & Implementation Slices

1. **Slice 1 — `internal/egressproxy` core + empirical harness CA gate:**
   Implement `ca.go`, `rules.go`, and `proxy.go` with full unit and `httptest` coverage
   (constant-time session auth, active-connection teardown on `Unregister`, per-session tunnel
   cap, hardened `PublicAddress` + multi-IP fallback, `bufferedConn` MITM, SSE streaming,
   WebSocket upgrade transport, cross-origin `3xx` non-redirect test, `Host`-parity rejection,
   duplicate auth header rejection, and Git unauthenticated-then-Basic flow). Empirically
   verify `claude`, `codex`, `gh`, and `git` trust the ephemeral CA inside `runner.Dockerfile`.
2. **Slice 2 — `config.Docker.Egress`, managed bridge, and lifecycle:**
   Add `egress:` config + fail-closed validation in `internal/config/docker.go`,
   `EnsureEgressNetwork` (with interface IPv4 fallback and strict `netip.ParseAddr` guard),
   proxy startup in `agentrunner.NewDocker`, and `io.Closer` teardown in `internal/cli/runner.go`
   (with ephemeral port override for `runner check`).
3. **Slice 3 — `dockerrunner` integration, CA assembly, `runner check`, and docs:**
   Wire per-run session registration, per-run `proxy-ca.crt` mount, `NO_PROXY`, placeholder
   injection, in-container CA bundle assembly in `dockerrunner.Sandbox`, `egress-check` probe
   in `machinist runner check`, and update `docs/runners.md`, `docs/credentials.md`, and
   `SECURITY.md`.

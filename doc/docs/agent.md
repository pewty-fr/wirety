---
id: agent
title: Agent
sidebar_position: 6
---

The Wirety Agent automates configuration retrieval and health reporting.

## Responsibilities
- Enrollment via token.
- Maintain WireGuard config up-to-date (poll/WebSocket-triggered).
- Heartbeat: hostname, uptime, endpoint observation, timestamps.

## CLI Options
```bash
wirety-agent [options]

Options:
  -server string
        Server base URL (no trailing /)
        (env: SERVER_URL, default: http://localhost:8080)
  -token string
        Enrollment token (required)
        (env: TOKEN)
  -config string
        Path to wireguard config file
        (env: WG_CONFIG_PATH)
  -apply string
        Apply method: wg-quick|syncconf
        (env: WG_APPLY_METHOD, default: syncconf)
  -nat-interfaces string
        Comma-separated list of NAT interfaces (env: NAT_INTERFACES)
        Default: auto-detect all egress interfaces from the routing table
  -portal-url string
        Captive portal page URL
        (env: CAPTIVE_PORTAL_URL, default: <SERVER_URL>/captive-portal)
  -server-host string
        Override the HTTP Host header for all requests to the server
        (env: SERVER_HOST, default: derived from -server URL)
        Useful when accessing the Wirety server by IP behind a reverse proxy
        that routes by hostname (e.g. SERVER_URL=http://10.0.0.7 SERVER_HOST=wirety.internal)
  -skip-tls-verify
        Disable TLS certificate verification for connections to the server
        (env: SKIP_TLS_VERIFY, default: false)
        Use only when the server uses a self-signed or internally-signed certificate
        that the agent host cannot verify. Never use in production with public certificates.
  -log-level string
        Log verbosity: trace|debug|info|warn|error|fatal
        (env: LOG_LEVEL, default: info)
  -log-format string
        Log output format: text|json
        (env: LOG_FORMAT, default: text)
  -audit-log
        Emit audit events to stdout, in the -log-format format
        (env: AUDIT_LOG, default: false)
  -jump-host-ports string
        Jump peer: ports of this host that signed-in peers can reach through
        the tunnel, e.g. 22/tcp,9100 (env: JUMP_HOST_PORTS, default: none)
        See "Jump Host Services" below
```

## Usage Example
```bash
# Run agent — NAT interfaces are auto-detected from the routing table
export TOKEN=<ENROLLMENT_TOKEN>
export SERVER_URL=https://wirety.example.com
wirety-agent

# Explicit NAT interfaces (jump peer with internet + private VLAN egress)
wirety-agent -server https://wirety.example.com -token <TOKEN> -nat-interfaces ens2,ens6

# Environment variable equivalent
export NAT_INTERFACES=ens2,ens6
wirety-agent

# Access server by IP (no DNS) with Host header for reverse proxy routing
wirety-agent -server http://10.0.0.7 -server-host wirety.internal -token <TOKEN>

# Environment variable equivalent
export SERVER_URL=http://10.0.0.7
export SERVER_HOST=wirety.internal
wirety-agent

# Reverse proxy with self-signed certificate (disable TLS verification)
wirety-agent \
  -server https://10.0.0.1 \
  -server-host wirety.internal \
  -portal-url https://wirety.internal/captive-portal \
  -skip-tls-verify \
  -token <TOKEN>

# Structured JSON logs at debug level (useful with log aggregators such as Loki / Datadog)
wirety-agent -log-format json -log-level debug

# Minimal output in production (warnings and above only)
wirety-agent -log-level warn

# Enable audit log alongside normal operation
wirety-agent -audit-log -log-format json

# Equivalent using environment variables
export LOG_FORMAT=json
export LOG_LEVEL=debug
export AUDIT_LOG=true
wirety-agent
```

## Reverse Proxy / No-DNS Access (`SERVER_HOST`)

When the Wirety server is deployed inside a private network behind a reverse proxy and no internal DNS is available, the agent can reach the server by IP while still sending the correct `Host` header for the proxy to route the request.

```bash
# Without DNS: connect to 10.0.0.7:80, but send "Host: wirety.internal"
# so Nginx / Caddy / Traefik routes the request to the Wirety backend.
wirety-agent \
  -server http://10.0.0.7 \
  -server-host wirety.internal \
  -token <TOKEN>
```

This is equivalent to:
```bash
curl http://10.0.0.7/api/v1/agent/resolve \
  -H "Host: wirety.internal" \
  -H "Authorization: Bearer <TOKEN>"
```

The `SERVER_HOST` override is applied to **all** outbound connections from the agent:
- Initial token resolution (`/api/v1/agent/resolve`)
- WebSocket connection (`/api/v1/ws`)
- Captive portal token creation (`/api/v1/captive-portal/token`)

### Captive portal vhost isolation

When the server is HTTPS, unauthenticated peers reach it through the agent's **SNI proxy**, which only lets the Wirety host names through: other virtual hosts sharing the server's IP:port (shared reverse proxy / ingress) stay unreachable until the peer authenticates. The allowed names are `SERVER_HOST`, the host of `SERVER_URL` and the host of `CAPTIVE_PORTAL_URL` (IP literals are ignored), plus the OIDC issuer host pushed by the server.

A bare-IP `SERVER_URL` is fine as long as a host name is known from `SERVER_HOST` or `CAPTIVE_PORTAL_URL`:

```bash
# Connects to 10.0.0.7, only "wirety.internal" is reachable before authentication
wirety-agent -server https://10.0.0.7 -server-host wirety.internal -token <TOKEN>
```

With a plain-HTTP server, or when no host name is known at all, there is nothing to filter on: every virtual host on the server's IP:port is reachable before authentication (the agent logs a warning). See [Reverse Proxy and Virtual Host Isolation](captive-portal#reverse-proxy-and-virtual-host-isolation).

## Jump Host Services (`JUMP_HOST_PORTS`)

On a jump peer, the agent filters what peers reach **on the jump host itself** through the tunnel — its WireGuard IP, or any of its addresses reached through the tunnel. Policies do not cover this: they govern what is routed *through* the jump. The `WIRETY_INPUT` / `WIRETY6_INPUT` chains, hooked in `INPUT` for the WireGuard interface only, allow:

| Who | What they reach on the jump host |
|-----|----------------------------------|
| Every peer | DNS (53), captive portal (80), HTTPS 443 (answered with a reset so browsers fail fast), SNI proxy (`HTTPS_PROXY_PORT`), the Wirety server when it runs on the jump host, ping |
| Signed-in peers | The above, plus the ports listed in `JUMP_HOST_PORTS` |

Everything else arriving through the tunnel for the jump host — `sshd`, exporters, databases — is dropped.

```bash
# SSH on the jump for signed-in peers
wirety-agent -server https://wirety.example.com -token <TOKEN> -jump-host-ports 22/tcp

# Several entries: port[/proto] or from-to[/proto], tcp by default
JUMP_HOST_PORTS=22,9100/tcp,60000-61000/udp
```

An invalid value stops the agent at startup. As for routed traffic, every packet is checked against the sign-in: when the peer signs out (session expired, revoked, network changed), its SSH session to the jump is cut. `sshd` still authenticates the user: restrict who may log in there (`AllowGroups`, keys).

:::caution Upgrading
Before this filter existed, every service of the jump host was reachable through the tunnel. If you administer the jump over the VPN, set `JUMP_HOST_PORTS=22/tcp` when upgrading the agent. Anything that reaches the jump host through the tunnel without a captive-portal sign-in (for example a monitoring server enrolled as a peer and scraping the jump's WireGuard IP) must use the private network instead.
:::

### Avoiding a lock-out

- **Only the WireGuard interface is filtered.** The agent never changes the `INPUT` policy nor touches the other interfaces: SSH to the jump from the private network (VPC, through a bastion), its public interface or the cloud console keeps working whatever happens on the tunnel side. Keep such a path open in your security groups: it is the break-glass access.
- **Over the tunnel, SSH needs a captive-portal sign-in.** While the Wirety server or the IdP is unavailable, nobody can sign in: use the private network path.
- **Lifting the filter by hand** (from the bastion or the console), until the agent's next firewall sync — stop the agent first to keep it lifted:

  ```bash
  iptables -D INPUT -i wg0 -j WIRETY_INPUT
  ip6tables -D INPUT -i wg0 -j WIRETY6_INPUT
  ```

## NAT Interface Detection

On jump peers, the agent adds a `MASQUERADE` rule for every egress interface so that forwarded traffic is correctly NATed regardless of which interface the routing table selects for a given destination.

By default the agent **auto-detects all egress interfaces** by scanning the routing table (`ip route show`) and keeping every interface that:
- Has an IPv4 address
- Is not loopback (`lo`)
- Is not the WireGuard interface itself

This means a jump peer with both an internet uplink (`ens2`) and a private VLAN interface (`ens6`) will automatically get `MASQUERADE` on both, allowing peers to reach resources behind either interface.

Use `NAT_INTERFACES` to override when auto-detection picks up unwanted interfaces:

```bash
# Only NAT through the private VLAN interface
export NAT_INTERFACES=ens6
```

## Host Prerequisites
| Requirement | Reason |
|-------------|--------|
| WireGuard kernel/module | Interface creation |
| curl / TLS libs | Enrollment requests |
| Sufficient permissions | Configure network interface, run iptables |
| Port 80 free on WireGuard interface IP | Captive portal HTTP server binds to `<wg-ip>:80` (there is no HTTPS listener — unauthenticated `:443` is reset by iptables, not intercepted) |
| `nf_conntrack` kernel module | Conntrack state matching in captive portal firewall rules |
| Port 3129 free on WireGuard interface IP | SNI proxy for unauthenticated peers (HTTPS server only; change with `HTTPS_PROXY_PORT`) |

The agent calls `modprobe nf_conntrack` automatically at startup (and `nft_compat` on `iptables-nft` systems). These modules ship with the kernel on all mainstream distributions and require no manual installation. If one is unavailable, the agent logs a warning and continues. See [Kernel Module Requirements](captive-portal#kernel-module-requirements) for persistence and troubleshooting.

**Ubuntu 26.04 and later:** the `apparmor` package confines `/usr/bin/wg-quick` and `/usr/bin/wg`, and this applies to containers too, since they share the host's AppArmor policy. The agent's Docker image installs these tools in `/usr/local/bin`, so the profiles don't touch it (older images fail with `wg-quick: line 11: /usr/bin/readlink: Permission denied`). With the agent installed directly on the host, the profiles allow WireGuard configs under `/etc/wireguard` only: keep the default `WG_CONFIG_PATH`, or allow your path in `/etc/apparmor.d/local/wg-quick` and `/etc/apparmor.d/local/wg`.

## Logging

The agent uses [zerolog](https://github.com/rs/zerolog) for structured logging. Both the level and format are configurable via CLI flag or environment variable — the flag takes precedence.

### `LOG_LEVEL`

Controls which log entries are emitted.

| Value | When to use |
|-------|-------------|
| `trace` | Deep protocol-level debugging (very verbose) |
| `debug` | Development and integration testing |
| `info` | Normal production operation *(default)* |
| `warn` | Only warnings and errors |
| `error` | Only errors and fatal events |
| `fatal` | Silent except on crashes |

### `LOG_FORMAT`

| Value | Output | When to use |
|-------|--------|-------------|
| `text` | Coloured, human-readable console output *(default)* | Local development, direct terminal access |
| `json` | One JSON object per line | Log aggregators (Loki, Datadog, Elastic, etc.) |

**`text` sample:**
```
2:47PM INF websocket connected url=wss://wirety.example.com/api/v1/ws
2:47PM INF DNS server starting addr=10.255.0.1:53
```

**`json` sample:**
```json
{"level":"info","time":1744563600,"message":"websocket connected","url":"wss://wirety.example.com/api/v1/ws"}
{"level":"info","time":1744563600,"message":"DNS server starting","addr":"10.255.0.1:53"}
```

:::tip Production recommendation
Use `LOG_FORMAT=json` and `LOG_LEVEL=info` in production so that log lines are machine-parseable and can be ingested without extra parsing rules.
:::

## Security
- Token used only at enrollment; store ephemeral auth afterward.
- Private keys generated server-side; agent receives only public + config data.
- ACL blocking prevents agent from receiving updates (quarantine).

## Heartbeat Data
| Field | Description |
|-------|-------------|
| hostname | Reported system hostname |
| uptime | Seconds since boot |
| endpoint | Detected public endpoint |
| last_seen | Server timestamp |

## Future
- Automatic key rotation.
- Metrics emission (Prometheus).

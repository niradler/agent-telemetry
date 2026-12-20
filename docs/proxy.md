# Proxy for pinned telemetry

## When you need it

An organization can push managed settings that pin an agent's OTLP endpoint (for example Claude Code metrics to a
vendor). Managed settings override yours, so the agent reports a successful export and nothing reaches your gateway.
The proxy forwards that telemetry to its pinned destination unchanged and gives the gateway a copy.

## Set it up

Find the hosts in the pinned settings (`OTEL_EXPORTER_OTLP_*_ENDPOINT`) and list them in the gateway configuration:

```json
"proxy": { "hosts": ["otlp.example.com"] }
```

`port` is optional (default 3128, loopback only). The proxy needs the `claude` agent and a running gateway. Then:

```sh
agent-telemetry validate
agent-telemetry apply      # creates the proxy CA, writes the proxy settings into Claude Code
agent-telemetry install    # starts the gateway and the proxy at login
agent-telemetry status     # fails if the proxy is configured but not listening
```

Run `apply` and `install` again after changing `hosts`. Start a fresh Claude Code session.

## What it does

`agent-telemetry proxy` is an HTTPS proxy on 127.0.0.1, built into the same binary.

- Only the listed hosts on port 443 are decrypted. Every other connection is a TCP tunnel the proxy cannot read.
- Each request to a listed host goes to its original destination unchanged, with normal certificate checks. The
  status of each OTLP request is logged in `.gateway/proxy.log`.
- A copy of each OTLP body (`/v1/logs`, `/v1/metrics`, `/v1/traces`, up to 4 MiB) goes to the gateway's Claude receiver
  with the receiver key, never the original auth headers. It passes the same filter as everything else: no prompts,
  tool parameters or identity fields are stored.
- `apply` sets `HTTPS_PROXY`, a `NO_PROXY` list that keeps Anthropic traffic and loopback off the proxy, and
  `NODE_EXTRA_CA_CERTS` pointing at the proxy CA. The CA is trusted only by Claude Code, not system-wide. `apply`
  refuses to replace a proxy or CA it did not write. Removing `proxy` from the configuration and running `apply`
  takes the three settings out again.

## Risks

- While `HTTPS_PROXY` is set and the proxy is down, Claude Code's non-Anthropic traffic (HTTP MCP servers, WebFetch,
  telemetry) fails. The login service restarts it; `agent-telemetry status` exits non-zero while it is down.
- The CA key is `.gateway/proxy-ca.key` (mode 600). The CA carries a name constraint, so it can sign certificates for
  the listed hosts only; changing `hosts` replaces it.
- Your organization still receives everything it did before. Check that keeping a personal copy fits its policy.

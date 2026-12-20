# Tee proxy

## When you need it

An organization can push managed settings that pin an agent's OTLP endpoint (for example Claude Code metrics to a
vendor). Managed settings override yours, so the agent reports a successful export and nothing reaches your server.

## What it does

`agent-telemetry setup --tee-hosts host1,host2` starts mitmproxy on 127.0.0.1 (native `mitmdump` on macOS, via `brew install mitmproxy`; Docker or native on Linux):

- Only the listed hosts are decrypted (`--allow-hosts`). Every other connection is a raw tunnel the proxy cannot read.
- Each OTLP request is forwarded unchanged to its original destination; the upstream status is logged.
- A copy of the body (content type only, never the original auth headers) is sent to the local relay, which queues it
  and forwards it to your server. With `--gateway`, the copy goes to the gateway's Claude receiver instead
  (`http://127.0.0.1:<port>/claude`, authenticated with its receiver key), so it passes the same filter as everything
  else: no prompts, tool parameters or identity fields reach your server. Start the gateway before running setup.
- Claude Code gets `HTTPS_PROXY`, a `NO_PROXY` list that keeps Anthropic API traffic and your server off the proxy, and
  `NODE_EXTRA_CA_CERTS` pointing at the proxy CA. The CA is trusted only by Claude Code, not system-wide.

Find the hosts to list in the pinned settings (`OTEL_EXPORTER_OTLP_*_ENDPOINT`).

## Risks

- While `HTTPS_PROXY` is set and the proxy is down, Claude Code's non-Anthropic traffic (HTTP MCP servers, WebFetch,
  telemetry) fails. The proxy restarts automatically; `agent-telemetry status` shows its state.
- The proxy CA private key is in `~/.config/agent-telemetry/certs` (mode 700). Anyone with it can impersonate the listed
  hosts to Claude Code on this device. Do not copy it elsewhere.
- Your organization still receives everything it did before. Check that keeping a personal copy fits its policy.

Disable with `agent-telemetry setup --tee-hosts ''`.

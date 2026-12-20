"""mitmproxy addon: forward OTLP telemetry untouched, and send a copy of the body to your agent-telemetry server.

Use when an agent's OTLP export is pinned to another backend (for example by organization-managed settings)
and you still want your own copy. Run mitmproxy with --allow-hosts so only those telemetry hosts are decrypted;
every other connection stays a raw tunnel. Auth headers of the original request are never copied or logged.

Environment:
  TEE_TARGET  base URL of your collector, e.g. http://telemetry.example:4318
  TEE_TOKEN   bearer token for your collector (OTLP_TOKEN on the server)
  TEE_KEY     receiver key of the agent-telemetry gateway, when TEE_TARGET is its http://127.0.0.1:<port>/claude
"""
import os
import threading
import urllib.request

from mitmproxy import http

TARGET = os.environ.get("TEE_TARGET", "http://127.0.0.1:4318").rstrip("/")
TOKEN = os.environ.get("TEE_TOKEN", "")
KEY = os.environ.get("TEE_KEY", "")
SIGNALS = ("/v1/metrics", "/v1/logs", "/v1/traces")


def _send(signal: str, body: bytes, content_type: str) -> None:
    headers = {"Content-Type": content_type}
    if TOKEN:
        headers["Authorization"] = f"Bearer {TOKEN}"
    if KEY:
        headers["X-Gateway-Key"] = KEY
    try:
        req = urllib.request.Request(TARGET + signal, data=body, method="POST", headers=headers)
        with urllib.request.urlopen(req, timeout=10) as r:
            r.read()
    except Exception as e:
        print(f"tee copy failed {signal}: {e}", flush=True)


def request(flow: http.HTTPFlow) -> None:
    path = flow.request.path.split("?", 1)[0]
    if flow.request.method != "POST" or not path.endswith(SIGNALS):
        return
    signal = path[path.rindex("/v1/"):]
    body = flow.request.get_content(strict=False) or b""
    ctype = flow.request.headers.get("content-type", "application/x-protobuf")
    threading.Thread(target=_send, args=(signal, body, ctype), daemon=True).start()


def response(flow: http.HTTPFlow) -> None:
    path = flow.request.path.split("?", 1)[0]
    if path.endswith(SIGNALS):
        print(f"upstream {flow.request.pretty_host} {path} -> {flow.response.status_code}", flush=True)

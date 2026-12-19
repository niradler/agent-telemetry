#!/usr/bin/env python3
"""Ship Claude Code and Codex session transcripts to the agent-telemetry server (agents.transcript_events).

Reads ~/.config/agent-telemetry/config.json (written by `agent-telemetry setup`).
Incremental: per-file byte offsets in a state file, so it runs on a timer.
Idempotent: the table is a ReplacingMergeTree keyed by (source, session_id, event_id).
Stdlib only.

  import_transcripts.py                       # incremental, roots from config
  import_transcripts.py --full                # re-read everything
  import_transcripts.py --root claude:/backup/.claude/projects:laptop --full   # one-off extra root
"""
import argparse, base64, glob, json, os, socket, sys, urllib.parse, urllib.request
from pathlib import Path

HOME = Path.home()
CONFIG = Path(os.environ.get("AGENT_TELEMETRY_CONFIG", HOME / ".config/agent-telemetry/config.json"))
STATE = Path(os.environ.get("AGENT_TELEMETRY_STATE", HOME / ".local/state/agent-telemetry/import-state.json"))
DEFAULT_ROOTS = [{"agent": "claude", "path": "~/.claude/projects"}, {"agent": "codex", "path": "~/.codex/sessions"}]
TEXT_MAX = 20000
BATCH = 2000
CFG = {}


def load_config():
    cfg = json.loads(CONFIG.read_text()) if CONFIG.exists() else {}
    cfg.setdefault("device", socket.gethostname().split(".")[0])
    cfg.setdefault("ingest_url", "http://127.0.0.1:8123")
    cfg.setdefault("ingest_user", "telemetry_ingest")
    cfg.setdefault("ingest_password", "")
    cfg.setdefault("roots", DEFAULT_ROOTS)
    return cfg


def ch_insert(rows):
    if not rows:
        return
    body = "\n".join(json.dumps(r, ensure_ascii=False) for r in rows).encode()
    q = "INSERT INTO agents.transcript_events FORMAT JSONEachRow"
    req = urllib.request.Request(
        f"{CFG['ingest_url'].rstrip('/')}/?query={urllib.parse.quote(q)}&date_time_input_format=best_effort",
        data=body, method="POST")
    tok = base64.b64encode(f"{CFG['ingest_user']}:{CFG['ingest_password']}".encode()).decode()
    req.add_header("Authorization", f"Basic {tok}")
    with urllib.request.urlopen(req, timeout=120) as r:
        r.read()


def clip(s):
    if s is None:
        return ""
    if not isinstance(s, str):
        s = json.dumps(s, ensure_ascii=False)
    return s[:TEXT_MAX]


def blank(source, sid, eid, ts, typ, path, lineno, raw):
    return dict(source=source, host=CFG["_host"], session_id=sid or "", event_id=eid, ts=ts or "1970-01-01T00:00:00Z",
                type=typ or "", subtype="", role="", model="", cwd="", git_branch="", tool_name="",
                is_sidechain=0, input_tokens=0, output_tokens=0, cache_read_tokens=0,
                cache_write_tokens=0, reasoning_tokens=0, text="", raw=raw, file=path, line=lineno)


# ---------------- Claude Code ----------------
def claude_rows(d, raw, path, lineno, ctx):
    sid = d.get("sessionId") or ctx.setdefault("sid", Path(path).stem)
    r = blank("claude_code", sid, d.get("uuid") or f"{Path(path).name}:{lineno}", d.get("timestamp") or ctx.get("last_ts"),
              d.get("type"), path, lineno, raw)
    if d.get("timestamp"):
        ctx["last_ts"] = d["timestamp"]
    r["cwd"] = d.get("cwd") or ""
    r["git_branch"] = d.get("gitBranch") or ""
    r["is_sidechain"] = 1 if d.get("isSidechain") else 0
    m = d.get("message") if isinstance(d.get("message"), dict) else None
    if m:
        r["role"] = m.get("role") or ""
        r["model"] = m.get("model") or ""
        content = m.get("content")
        texts, tool = [], ""
        if isinstance(content, str):
            texts.append(content); r["subtype"] = "text"
        elif isinstance(content, list):
            for b in content:
                bt = b.get("type")
                if bt == "text":
                    texts.append(b.get("text", "")); r["subtype"] = r["subtype"] or "text"
                elif bt == "thinking":
                    texts.append(b.get("thinking", "")); r["subtype"] = r["subtype"] or "thinking"
                elif bt == "tool_use":
                    tool = b.get("name", ""); r["subtype"] = "tool_call"
                    texts.append(clip(b.get("input")))
                elif bt == "tool_result":
                    r["subtype"] = "tool_result"
                    c = b.get("content")
                    texts.append(c if isinstance(c, str) else clip(c))
        r["tool_name"] = tool
        r["text"] = clip("\n".join(t for t in texts if t))
        # Claude Code writes one line per content block, each repeating the message usage:
        # count usage once per API message id.
        u = m.get("usage")
        mid = m.get("id") or d.get("requestId")
        if u and mid and mid not in ctx.setdefault("seen_msg", set()):
            ctx["seen_msg"].add(mid)
            r["input_tokens"] = u.get("input_tokens") or 0
            r["output_tokens"] = u.get("output_tokens") or 0
            r["cache_read_tokens"] = u.get("cache_read_input_tokens") or 0
            r["cache_write_tokens"] = u.get("cache_creation_input_tokens") or 0
            r["reasoning_tokens"] = (u.get("output_tokens_details") or {}).get("thinking_tokens") or 0
    return [r]


# ---------------- Codex ----------------
def codex_rows(d, raw, path, lineno, ctx):
    p = d.get("payload") if isinstance(d.get("payload"), dict) else {}
    typ = d.get("type")
    if typ == "session_meta":
        ctx["sid"] = p.get("id") or p.get("session_id")
        ctx["cwd"] = p.get("cwd") or ""
        ctx["branch"] = (p.get("git") or {}).get("branch") or ""
    if typ == "turn_context":
        ctx["cwd"] = p.get("cwd") or ctx.get("cwd", "")
        ctx["model"] = p.get("model") or ctx.get("model", "")
    if typ == "event_msg" and p.get("type") == "thread_settings_applied":
        ctx["model"] = (p.get("thread_settings") or {}).get("model") or ctx.get("model", "")
    sid = ctx.get("sid") or p.get("session_id") or p.get("thread_id") or Path(path).stem
    eid = p.get("id") if typ == "response_item" and p.get("id") else f"{Path(path).name}:{d.get('ordinal', lineno)}"
    r = blank("codex", sid, eid, d.get("timestamp") or ctx.get("last_ts"), typ, path, lineno, raw)
    r["subtype"] = p.get("type") or ""
    r["cwd"] = ctx.get("cwd", "")
    r["git_branch"] = ctx.get("branch", "")
    r["model"] = p.get("model") or ctx.get("model", "")
    pt = p.get("type")
    if typ == "response_item":
        r["role"] = p.get("role") or ""
        if pt == "message":
            r["text"] = clip("\n".join(c.get("text", "") for c in p.get("content") or [] if isinstance(c, dict)))
            if r["role"] == "user":
                r["type"] = "user_message"
        elif pt in ("function_call", "custom_tool_call", "local_shell_call", "web_search_call"):
            r["subtype"] = "tool_call"
            r["role"] = "assistant"
            r["tool_name"] = p.get("name") or pt
            r["text"] = clip(p.get("input") or p.get("arguments") or p.get("action"))
        elif pt in ("function_call_output", "custom_tool_call_output"):
            r["subtype"] = "tool_result"
            r["text"] = clip(p.get("output"))
        elif pt == "reasoning":
            r["text"] = clip("\n".join(s.get("text", "") for s in p.get("summary") or [] if isinstance(s, dict)))
        elif pt == "additional_tools":
            r["text"] = ""
    elif typ == "token_usage_record":
        u = p.get("usage") or {}
        cached = u.get("cached_input_tokens") or 0
        r["input_tokens"] = max((u.get("input_tokens") or 0) - cached, 0)
        r["output_tokens"] = u.get("output_tokens") or 0
        r["cache_read_tokens"] = cached
        r["cache_write_tokens"] = u.get("cache_write_input_tokens") or 0
        r["reasoning_tokens"] = u.get("reasoning_output_tokens") or 0
    elif typ == "event_msg" and pt == "item_completed":
        item = p.get("item") or {}
        if item.get("type") == "UserMessage":
            r["role"] = "user"
            r["text"] = clip("\n".join(c.get("text", "") for c in item.get("content") or [] if isinstance(c, dict)))
    elif typ == "event_msg" and pt == "task_complete":
        r["role"] = "assistant"
        r["text"] = clip(p.get("last_agent_message"))
    return [r]


def first_timestamp(path):
    with open(path, "rb") as f:
        for i, bline in enumerate(f):
            if i > 200:
                break
            try:
                d = json.loads(bline)
            except Exception:
                continue
            ts = isinstance(d, dict) and d.get("timestamp")
            if ts:
                return ts
    from datetime import datetime, timezone
    return datetime.fromtimestamp(os.path.getmtime(path), timezone.utc).isoformat()


def import_file(path, parser, state, full):
    size = os.path.getsize(path)
    st = state.get(path, {})
    off = 0 if full else st.get("offset", 0)
    lineno = 0 if full else st.get("line", 0)
    if off > size:          # rewritten/truncated
        off, lineno = 0, 0
    if off == size:
        return 0
    ctx = {} if full or off == 0 else dict(st.get("ctx", {}))
    if "last_ts" not in ctx:   # header lines carry no timestamp: borrow the file's first one
        ctx["last_ts"] = first_timestamp(path)
    ctx["seen_msg"] = set(ctx.get("seen_msg", []))
    rows, n = [], 0
    with open(path, "rb") as f:
        f.seek(off)
        for bline in f:
            if not bline.endswith(b"\n"):     # partial line still being written
                break
            off += len(bline); lineno += 1
            raw = bline.decode("utf-8", "replace").strip()
            if not raw:
                continue
            try:
                d = json.loads(raw)
            except json.JSONDecodeError:
                continue
            if not isinstance(d, dict):
                continue
            rows.extend(parser(d, raw, path, lineno, ctx))
            if len(rows) >= BATCH:
                ch_insert(rows); n += len(rows); rows = []
    ch_insert(rows); n += len(rows)
    keep = {k: v for k, v in ctx.items() if k != "seen_msg"}
    keep["seen_msg"] = list(ctx["seen_msg"])[-500:]
    state[path] = {"offset": off, "line": lineno, "ctx": keep}
    return n


def main():
    global CFG
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--full", action="store_true", help="ignore saved offsets and re-read everything")
    ap.add_argument("--root", action="append", default=[], metavar="AGENT:PATH[:DEVICE]",
                    help="import only this root (agent = claude or codex); repeatable")
    a = ap.parse_args()
    CFG = load_config()
    roots = CFG["roots"]
    if a.root:
        roots = []
        for spec in a.root:
            agent, _, rest = spec.partition(":")
            path, _, device = rest.partition(":")
            roots.append({"agent": agent, "path": path, "device": device or None})
    parsers = {"claude": claude_rows, "codex": codex_rows}
    state = {} if a.full or not STATE.exists() else json.loads(STATE.read_text())
    if a.full and STATE.exists() and a.root:
        state = json.loads(STATE.read_text())
    total = files = 0
    for root in roots:
        parser = parsers.get(root["agent"])
        base = Path(os.path.expanduser(root["path"]))
        if parser is None or not base.is_dir():
            continue
        CFG["_host"] = root.get("device") or CFG["device"]
        for path in sorted(glob.glob(str(base / "**/*.jsonl"), recursive=True)):
            try:
                n = import_file(path, parser, state, a.full)
            except Exception as e:
                print(f"ERROR {path}: {e}", file=sys.stderr)
                continue
            if n:
                files += 1; total += n
    STATE.parent.mkdir(parents=True, exist_ok=True)
    STATE.write_text(json.dumps(state))
    print(f"imported {total} rows from {files} files")


if __name__ == "__main__":
    main()

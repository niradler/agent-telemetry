"""Read local agent history without exporting prompts, paths, tool arguments or credentials."""

import collections
import datetime
import hashlib
import json
import os
import sqlite3
from pathlib import Path

HOME = Path.home()

COUNTS = collections.Counter()
SEEN = set()


def timestamp(value):
    if isinstance(value, (int, float)):
        return int(value / 1000 if value > 10**11 else value)
    if isinstance(value, str):
        try:
            return int(datetime.datetime.fromisoformat(value).timestamp())
        except ValueError:
            return 0
    return 0


def row(
    agent, sid, ts, kind, incoming=0, outgoing=0, cache=0, writes=0, tools=0, prompts=0
):
    key = hashlib.sha256((agent + str(sid)).encode()).hexdigest()[:24]
    return (
        agent,
        key,
        ts,
        kind,
        int(incoming or 0),
        int(outgoing or 0),
        int(cache or 0),
        int(writes or 0),
        tools,
        prompts,
    )


def transcript(file, agent):
    sid = file.stem
    identified = False
    last = 0
    messages = []
    with file.open("rb") as stream:
        size = os.fstat(stream.fileno()).st_size
        while stream.tell() < size:
            line = stream.readline()
            try:
                d = json.loads(line)
            except (ValueError, UnicodeError):
                COUNTS["malformed"] += 1
                continue
            if not isinstance(d, dict):
                COUNTS["nonobject"] += 1
                continue
            last = timestamp(d.get("timestamp")) or last
            typ = d.get("type")
            usage, tools, prompts = {}, 0, 0
            kind = "other"
            if agent == "Claude Code":
                sid = d.get("sessionId") or sid
                m = d.get("message")
                m = m if isinstance(m, dict) else {}
                blocks = m.get("content")
                blocks = (
                    [b for b in blocks if isinstance(b, dict)]
                    if isinstance(blocks, list)
                    else []
                )
                tools = sum(b.get("type") == "tool_use" for b in blocks)
                prompts = int(
                    typ == "user"
                    and m.get("role") == "user"
                    and not d.get("isSidechain")
                    and d.get("promptSource") != "system"
                    and not any(b.get("type") == "tool_result" for b in blocks)
                )
                mid = m.get("id") or d.get("requestId")
                if mid and m.get("usage") and (agent, mid) not in SEEN:
                    SEEN.add((agent, mid))
                    usage = m["usage"]
                incoming = usage.get("input_tokens", 0)
                cache = usage.get("cache_read_input_tokens", 0)
                writes = usage.get("cache_creation_input_tokens", 0)
            else:
                p = d.get("payload")
                p = p if isinstance(p, dict) else {}
                if typ == "session_meta" and not identified:
                    sid = p.get("id") or p.get("session_id") or sid
                    identified = True
                tools = int(
                    typ == "response_item"
                    and p.get("type")
                    in (
                        "function_call",
                        "custom_tool_call",
                        "web_search_call",
                        "local_shell_call",
                    )
                )
                item = p.get("item") or {}
                prompts = int(
                    typ == "event_msg"
                    and p.get("type") == "item_completed"
                    and isinstance(item, dict)
                    and item.get("type") == "UserMessage"
                )
                if typ == "token_usage_record":
                    rid = p.get("response_id")
                    if not rid or (agent, rid) not in SEEN:
                        usage = p.get("usage") or {}
                        if rid:
                            SEEN.add((agent, rid))
                cache = usage.get("cached_input_tokens", 0) or 0
                incoming = max(0, (usage.get("input_tokens") or 0) - cache)
                writes = usage.get("cache_write_input_tokens", 0)
            if tools:
                kind = "tool"
            elif prompts:
                kind = "user"
            elif usage:
                kind = "usage"
            messages.append(
                (
                    last,
                    kind,
                    incoming,
                    usage.get("output_tokens"),
                    cache,
                    writes,
                    tools,
                    prompts,
                )
            )
    first = next((m[0] for m in messages if m[0]), int(file.stat().st_mtime))
    if not messages:
        COUNTS["empty"] += 1
        return
    for ts, *values in messages:
        yield row(agent, sid, ts or first, *values)


def opencode(file):
    db = sqlite3.connect(file.as_uri() + "?mode=ro", uri=True, timeout=10)
    db.execute("BEGIN")
    tables = {
        r[0] for r in db.execute("SELECT name FROM sqlite_master WHERE type='table'")
    }
    seen = set()
    for version, messages, parts in [
        ("session_v2", "session_message", "session_part"),
        ("session", "message", "part"),
    ]:
        if version not in tables:
            continue
        active = set()
        for sid, ts, incoming, outgoing, cached, writes in db.execute(
            f"SELECT id,time_created,tokens_input,tokens_output,tokens_cache_read,tokens_cache_write FROM {version}"
        ):
            if sid in seen:
                COUNTS["overlap"] += 1
                continue
            active.add(sid)
            yield row(
                "OpenCode",
                sid,
                timestamp(ts),
                "session",
                incoming,
                outgoing,
                cached,
                writes,
            )
        role = "type" if version == "session_v2" else "json_extract(data,'$.role')"
        for sid, ts, typ in db.execute(
            f"SELECT session_id,time_created,{role} FROM {messages}"
        ):
            if sid in active:
                yield row(
                    "OpenCode",
                    sid,
                    timestamp(ts),
                    "user" if typ == "user" else "other",
                    prompts=int(typ == "user"),
                )
        kind = "type" if version == "session_v2" else "json_extract(data,'$.type')"
        for sid, ts in db.execute(
            f"SELECT session_id,time_created FROM {parts} WHERE {kind}='tool'"
        ):
            if sid in active:
                yield row("OpenCode", sid, timestamp(ts), "tool", tools=1)
        seen.update(active)
    db.close()


def snapshot():
    for name, root in [
        ("Claude Code", ".claude/projects"),
        ("Codex", ".codex/sessions"),
        ("Codex", ".codex/archived_sessions"),
    ]:
        for path in sorted((HOME / root).rglob("*.jsonl")):
            COUNTS[name + " files"] += 1
            yield from transcript(path, name)
    db = HOME / ".local/share/opencode/opencode.db"
    if db.exists():
        yield from opencode(db)


if __name__ == "__main__":
    sessions = collections.defaultdict(set)
    for agent, key, *_ in snapshot():
        sessions[agent].add(key)
    print({agent: len(keys) for agent, keys in sessions.items()})
    print(dict(COUNTS))

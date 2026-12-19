#!/usr/bin/env python3
import json, os, signal, sqlite3, subprocess, time, urllib.request, urllib.error
from datetime import datetime, timedelta, timezone

def req(method, url, body=None, headers=None, timeout=120):
    data = None if body is None else json.dumps(body).encode()
    h = {"content-type": "application/json"}
    if headers: h.update(headers)
    r = urllib.request.Request(url, data=data, headers=h, method=method)
    with urllib.request.urlopen(r, timeout=timeout) as resp:
        return resp.status, resp.read().decode()

def sse_events(raw):
    events = []
    for block in raw.replace("\r\n", "\n").split("\n\n"):
        ev = None; datas = []
        for line in block.splitlines():
            if line.startswith("event:"): ev = line[6:].strip()
            elif line.startswith("data:"): datas.append(line[5:].strip())
        if ev:
            try: data = json.loads("\n".join(datas)) if datas else {}
            except Exception: data = {"raw": "\n".join(datas)}
            events.append((ev, data))
    return events

def run(name, binary, extra_env, port, db):
    for ext in ("", "-wal", "-shm"):
        try: os.remove(db + ext)
        except FileNotFoundError: pass
    log = open(f"/tmp/day34-{name}.log", "w")
    inner = (
        "set -a; . ~/.env; set +a; "
        f"exec env NOTEAI_ADDR=127.0.0.1:{port} NOTEAI_DB={db} NOTEAI_REGISTRATION=open "
        "NOTEAI_DEFAULT_TZ=Europe/Moscow NOTEAI_OBSERVER_TOKEN=bench-token "
        "LLM_MODEL=opencode-go/deepseek-v4.1-flash "
        "EMBEDDING_BASE_URL=$LLM_BASE_URL EMBEDDING_API_KEY=$OPENAI_API_KEY "
        "EMBEDDING_MODEL=opencode-go/qwen3-embedding-8b EMBEDDING_EXTRA_HEADERS=\"$LLM_EXTRA_HEADERS\" "
        "LLM_INPUT_PRICE_PER_1M=0.12 LLM_OUTPUT_PRICE_PER_1M=0.48 "
        "LLM_CHEAP_INPUT_PRICE_PER_1M=0.07 LLM_CHEAP_OUTPUT_PRICE_PER_1M=0.281 "
        f"{extra_env} {binary}"
    )
    proc = subprocess.Popen(["bash", "-lc", inner], stdout=log, stderr=subprocess.STDOUT)
    base = f"http://127.0.0.1:{port}"
    try:
        for _ in range(80):
            if proc.poll() is not None: raise RuntimeError(f"server exited {name}")
            try:
                req("GET", base + "/healthz", timeout=2)
                break
            except Exception:
                time.sleep(0.25)
        else: raise RuntimeError("server did not start")
        _, raw = req("POST", base + "/api/v1/auth/register", {"handle": "bench", "password": "bench-pass-123"})
        token = json.loads(raw)["token"]
        H = {"authorization": "Bearer " + token}
        # Seed representative data (embeddings are indexed here, excluded from scenario telemetry)
        notes = [
            ("Поездка в Казань: отель", "Гостиница «Волга», улица Баумана. Заезд после 14:00, поздний заезд до 23:00. Номер брони не записан.", "казань, отель"),
            ("Ремонт: электрика", "Мастер Сергей поменяет розетки. Срок до 22 декабря.", "ремонт"),
            ("Поездка в Казань: билеты", "Ласточка 802, 20 декабря 07:40, вагон 4, места 12 и 13.", "казань, билеты"),
        ]
        note_ids = []
        for t, b, tags in notes:
            _, raw = req("POST", base + "/api/v1/notes", {"title": t, "body": b, "tags": tags}, H)
            note_ids.append(json.loads(raw)["id"])
        due = (datetime.now(timezone.utc) + timedelta(days=2)).replace(hour=7, minute=40, second=0, microsecond=0).isoformat()
        _, raw = req("POST", base + "/api/v1/plans", {"title": "Поезд в Казань", "due_at": due}, H)
        dbc = sqlite3.connect(db)
        time.sleep(0.2)
        m0 = dbc.execute("select coalesce(max(id),0) from model_calls").fetchone()[0]
        t0 = dbc.execute("select coalesce(max(id),0) from tool_calls").fetchone()[0]
        started = time.time()
        errors = []
        parse_out = []
        for _ in range(3):
            st, raw = req("POST", base + "/api/v1/plans/parse", {"text": "записаться к стоматологу в среду в 14:00", "tz": "Europe/Moscow"}, H)
            if st != 200: errors.append(f"parse {st}")
            parse_out.append(json.loads(raw))
        asks = []
        for q in ["Что у меня в планах на этой неделе?", "Что у меня в планах на этой неделе?", "Найди заметку про отель в Казани"]:
            st, raw = req("POST", base + "/api/v1/ask", {"question": q}, H)
            if "event: error" in raw: errors.append(f"ask error: {raw[-200:]}")
            asks.append({"q": q, "events": sse_events(raw)})
        # Mutating scenario: two tools + confirmation
        q = "Найди заметку про отель в Казани и добавь план «Уточнить поздний заезд» на завтра в 20:00"
        st, raw = req("POST", base + "/api/v1/ask", {"question": q}, H)
        ev = sse_events(raw)
        action = next((d.get("action_id") for e, d in ev if e == "confirm_required"), None)
        confirm_raw = ""
        if action:
            _, confirm_raw = req("POST", base + "/api/v1/ask/confirm", {"action_id": action, "approve": True}, H)
            cev = sse_events(confirm_raw)
            if any(e == "error" for e, _ in cev): errors.append("confirm error")
        else:
            errors.append("no confirm_required")
        elapsed = time.time() - started
        time.sleep(0.5)
        mrows = dbc.execute("select model, kind, outcome, count(*), sum(prompt_tokens), sum(completion_tokens), sum(cost_usd), sum(duration_ms) from model_calls where id>? group by model,kind,outcome order by model,kind", (m0,)).fetchall()
        trows = dbc.execute("select tool, outcome, count(*) from tool_calls where id>? group by tool,outcome order by tool", (t0,)).fetchall()
        dbc.close()
        _, metrics_raw = req("GET", base + "/metrics")
        cache = [ln for ln in metrics_raw.splitlines() if ln.startswith("noteai_cache_events_total")]
        total = {
            "requests": sum(r[3] for r in mrows if r[1] in ("ask", "plan_parse")),
            "cost_usd": round(sum(r[6] or 0 for r in mrows if r[1] in ("ask", "plan_parse")), 8),
            "prompt_tokens": sum(r[4] or 0 for r in mrows if r[1] in ("ask", "plan_parse")),
            "completion_tokens": sum(r[5] or 0 for r in mrows if r[1] in ("ask", "plan_parse")),
        }
        return {
            "name": name, "elapsed_s": round(elapsed, 2), "errors": errors,
            "models": [{"model": r[0], "kind": r[1], "outcome": r[2], "calls": r[3], "prompt": r[4], "completion": r[5], "cost": round(r[6] or 0, 8), "duration_ms": r[7]} for r in mrows],
            "tools": [{"tool": r[0], "outcome": r[1], "calls": r[2]} for r in trows],
            "parse_answers": [p.get("title") for p in parse_out],
            "simple_ask_done": [dict(d) for a in asks[:2] for e, d in a["events"] if e == "done"],
            "ask_errors": [d for a in asks for e, d in a["events"] if e == "error"],
            "confirm_done": next((dict(d) for e, d in sse_events(confirm_raw) if e == "done"), None) if confirm_raw else None,
            "cache_metrics": cache, "scenario_totals": total,
        }
    finally:
        proc.send_signal(signal.SIGINT)
        try: proc.wait(timeout=5)
        except Exception: proc.kill()
        log.close()

if __name__ == "__main__":
    print(json.dumps(run("before", "/tmp/noteai-day34-before", "", 8111, "/tmp/day34-before.db"), ensure_ascii=False, indent=2))
    print(json.dumps(run("after", "/tmp/noteai-day34-after", "LLM_CHEAP_MODEL=opencode-go/hy4-flash", 8112, "/tmp/day34-after.db"), ensure_ascii=False, indent=2))

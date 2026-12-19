#!/usr/bin/env python3
import json, os, signal, sqlite3, subprocess, time, urllib.request, urllib.error, threading, statistics
from concurrent.futures import ThreadPoolExecutor

def req(method, url, body=None, headers=None, timeout=120):
    data = None if body is None else json.dumps(body).encode()
    h = {"content-type": "application/json"}
    if headers: h.update(headers)
    r = urllib.request.Request(url, data=data, headers=h, method=method)
    try:
        with urllib.request.urlopen(r, timeout=timeout) as resp:
            return resp.status, resp.read().decode(), dict(resp.headers)
    except urllib.error.HTTPError as e:
        return e.code, e.read().decode(), dict(e.headers)

def sse_events(raw):
    events=[]
    for block in raw.replace("\r\n","\n").split("\n\n"):
        ev=None; datas=[]
        for line in block.splitlines():
            if line.startswith("event:"): ev=line[6:].strip()
            elif line.startswith("data:"): datas.append(line[5:].strip())
        if ev:
            try: d=json.loads("\n".join(datas)) if datas else {}
            except Exception: d={"raw":"\n".join(datas)}
            events.append((ev,d))
    return events

class Server:
    def __init__(self, name, port, extra="", dead_llm=False):
        self.name=name; self.port=port; self.db=f"/tmp/day34-limits-{name}.db"
        for ext in ("","-wal","-shm"):
            try: os.remove(self.db+ext)
            except FileNotFoundError: pass
        self.log=open(f"/tmp/day34-limits-{name}.log","w")
        llm_extra = "LLM_BASE_URL=http://127.0.0.1:1/v1 LLM_CHEAP_MODEL= " if dead_llm else "LLM_CHEAP_MODEL=opencode-go/hy4-flash LLM_CHEAP_REASONING_EFFORT=none "
        inner=("set -a; . ~/.env; set +a; exec env "
            f"NOTEAI_ADDR=127.0.0.1:{port} NOTEAI_DB={self.db} NOTEAI_REGISTRATION=open NOTEAI_DEFAULT_TZ=Europe/Moscow "
            "NOTEAI_REQUEST_TIMEOUT=60s LLM_MODEL=opencode-go/deepseek-v4.1-flash "
            f"{llm_extra}"
            "EMBEDDING_BASE_URL=$LLM_BASE_URL EMBEDDING_API_KEY=$OPENAI_API_KEY EMBEDDING_MODEL=opencode-go/qwen3-embedding-8b "
            "EMBEDDING_EXTRA_HEADERS=\"$LLM_EXTRA_HEADERS\" "
            "LLM_INPUT_PRICE_PER_1M=0.12 LLM_OUTPUT_PRICE_PER_1M=0.48 LLM_CHEAP_INPUT_PRICE_PER_1M=0.07 LLM_CHEAP_OUTPUT_PRICE_PER_1M=0.281 "
            f"{extra} /tmp/noteai-day34-limits")
        self.proc=subprocess.Popen(["bash","-lc",inner],stdout=self.log,stderr=subprocess.STDOUT)
        self.base=f"http://127.0.0.1:{port}"
        for _ in range(100):
            if self.proc.poll() is not None: raise RuntimeError(f"{name} exited")
            try:
                st,_,_=req("GET",self.base+"/healthz",timeout=2)
                if st==200: break
            except Exception: time.sleep(.2)
        else: raise RuntimeError(f"{name} did not start")
    def token(self, handle="bench"):
        st,raw,_=req("POST",self.base+"/api/v1/auth/register",{"handle":handle,"password":"bench-pass-123"})
        if st not in (200,201): raise RuntimeError(f"register {st} {raw}")
        tok=json.loads(raw)["token"]; return tok, {"authorization":"Bearer "+tok}
    def close(self):
        self.proc.send_signal(signal.SIGINT)
        try: self.proc.wait(timeout=5)
        except Exception: self.proc.kill()
        self.log.close()

def seed(s):
    tok,H=s.token()
    notes=[("Поездка в Казань: отель","Гостиница «Волга», улица Баумана. Заезд после 14:00, поздний заезд до 23:00. Номер брони не записан.","казань, отель"),
           ("Ремонт: электрика","Мастер Сергей поменяет розетки. Срок до 22 декабря.","ремонт"),
           ("Поездка в Казань: билеты","Ласточка 802, 20 декабря 07:40.","казань, билеты")]
    for t,b,tags in notes:
        st,raw,_=req("POST",s.base+"/api/v1/notes",{"title":t,"body":b,"tags":tags},H)
        if st!=201: raise RuntimeError(f"note {st} {raw}")
    due=(time.strftime("%Y-%m-%dT%H:%M:%SZ",time.gmtime(time.time()+172800)))
    st,raw,_=req("POST",s.base+"/api/v1/plans",{"title":"Поезд в Казань","due_at":due},H)
    if st!=201: raise RuntimeError(f"plan {st} {raw}")
    return tok,H

out={}
# 1. Load test
s=Server("load",8121,"NOTEAI_RATE_PER_MINUTE=200 NOTEAI_RATE_PER_DAY=2000 NOTEAI_DAILY_BUDGET_USD=5 NOTEAI_QUEUE_CONCURRENCY=8 NOTEAI_QUEUE_MAX_WAITING=40 NOTEAI_QUEUE_WAIT_TIMEOUT=30s")
try:
    tok,H=seed(s)
    jobs=[("parse",{"text":"записаться к стоматологу в среду в 14:00","tz":"Europe/Moscow"}) for _ in range(12)]
    jobs += [("ask",{"question":"Что у меня в планах на этой неделе?"}) for _ in range(12)]
    jobs += [("ask",{"question":"Что написано в заметке про отель?"}) for _ in range(6)]
    def run(j):
        kind,body=j; path="/api/v1/plans/parse" if kind=="parse" else "/api/v1/ask"
        t0=time.time(); st,raw,_=req("POST",s.base+path,body,H,timeout=90); dt=time.time()-t0
        errs=([d for e,d in sse_events(raw) if e=="error"] if kind=="ask" else [])
        return st,dt,errs,raw
    t0=time.time()
    with ThreadPoolExecutor(max_workers=12) as ex: results=list(ex.map(run,jobs))
    wall=time.time()-t0
    lat=sorted(r[1] for r in results)
    ok=sum(1 for r in results if r[0]==200 and not (r[0]==200 and r[2]))
    fail=[{"status":r[0],"dt":round(r[1],3),"errs":r[2],"raw":r[3][:300]} for r in results if r[0]!=200 or (r[0]==200 and r[2])]
    _,met,_=req("GET",s.base+"/metrics")
    cache=[l for l in met.splitlines() if l.startswith(("noteai_cache_events_total","noteai_queue_events_total","noteai_queue_wait_seconds_count","noteai_limit_rejections_total"))]
    out["load"]={"jobs":len(jobs),"ok":ok,"failed":len(fail),"wall_s":round(wall,2),"avg_s":round(statistics.mean(lat),2),"p95_s":round(lat[int(.95*(len(lat)-1))],2),"max_s":round(max(lat),2),"cache_queue_metrics":cache,"failures":fail[:3]}
finally: s.close()

# 2. Per-user rate limit (3 per minute)
s=Server("ratelimit",8122,"NOTEAI_RATE_PER_MINUTE=3 NOTEAI_RATE_PER_DAY=100 NOTEAI_DAILY_BUDGET_USD=5")
try:
    tok,H=seed(s)
    steps=[]
    for i in range(5):
        st,raw,hdr=req("POST",s.base+"/api/v1/ask",{"question":f"Что у меня в планах? вариант {i}"},H)
        steps.append({"i":i+1,"status":st,"retry_after":hdr.get("Retry-After"),"body":(raw[:350] if st!=200 else sse_events(raw)[-1][0])})
    _,met,_=req("GET",s.base+"/metrics")
    out["rate_limit"]={"steps":steps,"limit_metrics":[l for l in met.splitlines() if "limit_rejections" in l or "cache_events" in l]}
finally: s.close()

# 3. Daily budget; cached answer still works
s=Server("budget",8123,"NOTEAI_DAILY_BUDGET_USD=0.00005")
try:
    tok,H=seed(s)
    st1,raw1,_=req("POST",s.base+"/api/v1/ask",{"question":"Что у меня в планах на этой неделе?"},H)
    st2,raw2,_=req("POST",s.base+"/api/v1/ask",{"question":"Что написано в заметке про отель?"},H)
    st3,raw3,_=req("POST",s.base+"/api/v1/ask",{"question":"Что у меня в планах на этой неделе?"},H)
    _,met,_=req("GET",s.base+"/metrics")
    out["budget"]={"first":{"status":st1,"answer":raw1[-500:] if st1==200 else raw1[:500]},
                   "second":{"status":st2,"body":raw2[:500]},
                   "cached_after_budget":{"status":st3,"cached":'"cached":true' in raw3,"body":raw3[-350:]},
                   "limit_metrics":[l for l in met.splitlines() if "limit_rejections" in l or "cache_events" in l]}
finally: s.close()

# 4. Queue full (concurrency 1, no waiting)
s=Server("queue",8124,"NOTEAI_QUEUE_CONCURRENCY=1 NOTEAI_QUEUE_MAX_WAITING=0 NOTEAI_QUEUE_WAIT_TIMEOUT=2s NOTEAI_RATE_PER_MINUTE=100")
try:
    tok,H=seed(s)
    res={}
    def first():
        res["first"]=req("POST",s.base+"/api/v1/ask",{"question":"Найди заметку про отель в Казани и расскажи подробно, что там написано"},H,timeout=90)
    t=threading.Thread(target=first); t.start(); time.sleep(0.25)
    st2,raw2,hdr2=req("POST",s.base+"/api/v1/ask",{"question":"Что у меня в планах на этой неделе?"},H)
    t.join()
    _,met,_=req("GET",s.base+"/metrics")
    out["queue"]={"first_status":res["first"][0],"second":{"status":st2,"body":raw2[:500],"retry_after":hdr2.get("Retry-After")},
                  "queue_metrics":[l for l in met.splitlines() if l.startswith("noteai_queue_")]}
finally: s.close()

# 5. Outage: model endpoint dead
s=Server("outage",8125,"LLM_MAX_ATTEMPTS=2 LLM_ATTEMPT_TIMEOUT=1s NOTEAI_QUEUE_CONCURRENCY=4",dead_llm=True)
try:
    tok,H=seed(s)
    st,raw,_=req("POST",s.base+"/api/v1/ask",{"question":"Что у меня в планах на этой неделе?"},H,timeout=30)
    ev=sse_events(raw)
    stp,rawp,_=req("POST",s.base+"/api/v1/plans/parse",{"text":"завтра в 10:00 позвонить врачу","tz":"Europe/Moscow"},H,timeout=30)
    out["outage"]={"ask_status":st,"ask_events":ev,"plan_parse_status":stp,"plan_parse_body":rawp[:500]}
finally: s.close()

print(json.dumps(out,ensure_ascii=False,indent=2))

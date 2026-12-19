#!/usr/bin/env python3
import json, os, signal, subprocess, time, urllib.request, urllib.error
from concurrent.futures import ThreadPoolExecutor, as_completed
from datetime import datetime, timedelta, timezone

def req(method, url, body=None, headers=None, timeout=120):
    data = None if body is None else json.dumps(body).encode()
    h = {"content-type": "application/json"}
    if headers: h.update(headers)
    r = urllib.request.Request(url, data=data, headers=h, method=method)
    with urllib.request.urlopen(r, timeout=timeout) as resp:
        return resp.status, resp.read().decode()

port=8113; db='/tmp/day34-load.db'
for ext in ('-wal','-shm'):
    try: os.remove(db+ext)
    except FileNotFoundError: pass
try: os.remove(db)
except FileNotFoundError: pass
log=open('/tmp/day34-load-server.log','w')
inner=("set -a; . ~/.env; set +a; exec env "
 f"NOTEAI_ADDR=127.0.0.1:{port} NOTEAI_DB={db} NOTEAI_REGISTRATION=open NOTEAI_DEFAULT_TZ=Europe/Moscow "
 "LLM_MODEL=opencode-go/deepseek-v4.1-flash LLM_CHEAP_MODEL=opencode-go/hy4-flash "
 "EMBEDDING_BASE_URL=$LLM_BASE_URL EMBEDDING_API_KEY=$OPENAI_API_KEY EMBEDDING_MODEL=opencode-go/qwen3-embedding-8b EMBEDDING_EXTRA_HEADERS=\"$LLM_EXTRA_HEADERS\" "
 "LLM_INPUT_PRICE_PER_1M=0.12 LLM_OUTPUT_PRICE_PER_1M=0.48 LLM_CHEAP_INPUT_PRICE_PER_1M=0.07 LLM_CHEAP_OUTPUT_PRICE_PER_1M=0.281 /tmp/noteai-day34-after")
proc=subprocess.Popen(['bash','-lc',inner],stdout=log,stderr=subprocess.STDOUT)
base=f'http://127.0.0.1:{port}'
try:
    for _ in range(80):
        try: req('GET',base+'/healthz',timeout=2); break
        except Exception: time.sleep(0.25)
    _,raw=req('POST',base+'/api/v1/auth/register',{'handle':'load','password':'load-pass-123'})
    token=json.loads(raw)['token']; H={'authorization':'Bearer '+token}
    req('POST',base+'/api/v1/notes',{'title':'Планы','body':'Купить хлеб; позвонить врачу в пятницу.'},H)
    req('POST',base+'/api/v1/notes',{'title':'Поездка','body':'Отель Волга, заезд в 14:00.'},H)
    due=(datetime.now(timezone.utc)+timedelta(days=1)).replace(hour=10,minute=0,second=0,microsecond=0).isoformat()
    req('POST',base+'/api/v1/plans',{'title':'Позвонить врачу','due_at':due},H)
    jobs=[('parse',{'text':'записаться к стоматологу в среду в 14:00','tz':'Europe/Moscow'}) for _ in range(12)]
    jobs += [('ask',{'question':'Что у меня в планах на этой неделе?'}) for _ in range(12)]
    jobs += [('ask',{'question':'Что написано в заметке про отель?'}) for _ in range(6)]
    def one(job):
        kind, payload = job
        t=time.time()
        try:
            if kind=='parse':
                st, raw = req('POST', base+'/api/v1/plans/parse', payload, H)
                ok = st==200 and '"source":"llm"' in raw
            else:
                st, raw = req('POST', base+'/api/v1/ask', payload, H)
                ok = st==200 and 'event: done' in raw and 'event: error' not in raw
            return ok, time.time()-t, None
        except Exception as e:
            return False, time.time()-t, str(e)
    t0=time.time()
    with ThreadPoolExecutor(max_workers=12) as ex:
        results=list(ex.map(one,jobs))
    wall=time.time()-t0
    ok=sum(1 for r in results if r[0]); lat=sorted(r[1] for r in results)
    _,h=req('GET',base+'/healthz')
    _,raw=req('GET',base+'/metrics')
    rss=next((ln for ln in raw.splitlines() if ln.startswith('process_resident_memory_bytes ')), '')
    cache=[ln for ln in raw.splitlines() if ln.startswith('noteai_cache_events_total')]
    print(json.dumps({'jobs':len(jobs),'ok':ok,'failed':len(jobs)-ok,'wall_s':round(wall,2),'avg_s':round(sum(lat)/len(lat),2),'p95_s':round(lat[int(len(lat)*0.95)-1],2),'max_s':round(lat[-1],2),'health':h.strip(),rss.split()[0]:rss.split()[1] if rss else '', 'cache':cache, 'errors':[r[2] for r in results if r[2]][:3]},ensure_ascii=False,indent=2))
finally:
    proc.send_signal(signal.SIGINT)
    try: proc.wait(timeout=5)
    except Exception: proc.kill()
    log.close()

# День 33. Мониторинг и агент-наблюдатель Note AI

Отчёт о выполненной задаче: мониторинг сервиса Note AI разворачивается
Ansible из GitHub Actions на том же VPS, собирает метрики по каждому запросу
к модели, а агент-наблюдатель сам ходит во внутренний API мониторинга,
отвечает в VK и присылает сводки по расписанию и алерты о сбоях.

- Репозиторий: <https://github.com/DarkonGH/aiChallenge10-note-ai>
- Прод: <https://87-247-142-229.sslip.io>
- Grafana (логин/пароль из секрета `GRAFANA_ADMIN_PASSWORD`): <https://87-247-142-229.sslip.io/grafana/>
- Видео: `results/day33/day33-note-ai.mp4` — 145.0 с, 1352×970, 8 fps,
  h264, 1 037 453 байта, SHA-256
  `f3e4e1b544804337b3b041da2e26b6904042ac75b4586b9c58be006ee0a7b7af`
  (локальный файл, в git не коммитится через `.gitignore`; загружается в
  Drive отдельно)

## Что сделано

### 1. Стек мониторинга на том же VPS, без ручной настройки

Ansible-плейбук (`deploy/ansible/playbook.yml`, тег `provision`) ставит и
настраивает на VPS рядом с `note-ai` и `nginx`:

| Компонент | Где слушает | Назначение |
|---|---|---|
| VictoriaMetrics 1.158.0 | `127.0.0.1:8428` | хранилище метрик, retention 7 дней, лимит по свободному диску |
| node_exporter 1.13.1 | `127.0.0.1:9100` | CPU/память/диск/сеть + systemd-юниты (`--collector.systemd`) |
| Grafana 13.4.0 | `127.0.0.1:3000`, снаружи `/grafana/` через nginx | дашборд «Note AI / AI-агент», 25 панелей |
| Note AI `/metrics` | `127.0.0.1:8080` | HTTP/агент/инструменты/LLM/эмбеддинги/RAG/Go-процесс |

Провижининг полностью в git:

- `deploy/ansible/templates/victoriametrics.service.j2`,
  `victoriametrics.scrape.yml.j2` — сервис и скрейп Note AI + node_exporter;
- `node-exporter.service.j2`, `grafana.ini.j2`, `grafana.env.j2`,
  `grafana.service.j2` — systemd-юниты и конфиги;
- `deploy/ansible/files/note-ai-dashboard.json` — дашборд,
  `grafana-datasource.yml`, `grafana-dashboards.yml` — провижининг datasource
  и дашборда;
- `nginx.conf.j2`/`nginx-limits.conf.j2` — `/grafana/` (WebSocket, свои
  security-заголовки), снаружи `/metrics` и `/api/v1/monitor/*` отдают `404`;
- `deploy/ansible/templates/observer.env.j2`, `note-ai-observer.service.j2` —
  окружение и systemd-юнит observer;
- `.github/workflows/deploy.yml` и `provision.yml` запускают
  `ansible-playbook --tags provision,release`; секреты (`GRAFANA_ADMIN_PASSWORD`,
  `OPENAI_API_KEY`, `NOTEAI_REGISTRATION_CODE`, VK и т.д.) передаются в env
  ранера и рендерятся на VPS в файлы `0600` с `no_log`.

Ручной настройки на VPS нет: пуш в `main` применяет конфиг и релиз, а
`provision.yml` (workflow_dispatch) поднимает всё с нуля. Сгенерированный на
VPS токен observer (`/etc/note-ai-observer/token`) не попадает в git.

### 2. Метрики по каждому запросу к модели

Что собирается:

- **Токены и стоимость**: `noteai_llm_tokens_total`,
  `noteai_llm_cost_usd_total`, `noteai_embedding_*`; клиент LLM включает
  `stream_options.include_usage`, парсит usage из стрима, при отсутствии usage
  оценивает токены; цены `*_PRICE_PER_1M` (по умолчанию 0.28/0.42/0.02).
- **Время ответа**: `noteai_llm_request_duration_seconds`,
  `noteai_http_request_duration_seconds`, `noteai_ask_duration_seconds`,
  `noteai_rag_*_duration_seconds`.
- **Инструменты**: `noteai_agent_tool_calls_total{tool,outcome}` — какие
  инструменты вызывались и сколько раз (`ok/error/pending/rejected/...`).
- **Ошибки, отмены и ретраи**: `noteai_llm_requests_total{outcome}`,
  `noteai_agent_confirmations_total`, `noteai_ask_runs_total`,
  метрики ретраев LLM/эмбеддингов (`429/5xx/сеть` — до 2 повторов до начала
  стрима).
- **RAG**: поиск/индексация/ошибки эмбеддингов.

Плюс персистентная история в SQLite Note AI: таблицы `model_calls`
(`run_id, kind, model, tokens, cost_usd, duration_ms, outcome, error_type,
attempts, created_at` — без текстов промптов/ответов) и `tool_calls`
(`run_id, tool, outcome, duration_ms, created_at`). Это позволяет агенту
отвечать не только по агрегированным Prometheus-метрикам, но и по конкретным
самым дорогим/медленным запросам.

Дашборд Grafana (25 панелей): доступность API/node/сервисов systemd,
RPS и 5xx, p95 API и агента, запросы по HTTP-маршрутам, исходы run/tool,
подтверждения, LLM/RAG-запросы и задержки, CPU/RAM/диск, RSS API, pending
actions, токены по типам, стоимость в час, ретраи, ошибки, отдельная панель
«Доступность сервисов systemd (note-ai, nginx)» по
`node_systemd_unit_state{name=~"note-ai.service|nginx.service",state="active"}`.
Для панели 5xx используется `or vector(0)`, чтобы при отсутствии 5xx
показывался `0`, а не `No data`.

### 3. Агент-наблюдатель и доставка сводок в VK

Отдельный Go-сервис `note-ai-observer` (`cmd/observer`,
`internal/observer`) запущен на том же VPS как systemd-юнит с `Restart=always`.
Канал доставки — **VK Messenger**: сообщество `aiChallengeObserver`
(`club244333112`), бот общается через Long Poll (`groups.getLongPollServer` +
`messages.getLongPollHistory`, исходящие HTTPS-запросы к `api.vk.com`, без
входящих портов). Отвечает только администратору `VK_ADMIN_USER_ID`
(пустой allowlist полностью отключает VK).

Доступ к API мониторинга:

- В Note AI добавлен внутренний API `/api/v1/monitor/health|overview|requests|tools|metrics`
  с Bearer-токеном `NOTEAI_OBSERVER_TOKEN`; снаружи nginx отдаёт `404`.
- Observer — отдельный процесс и **не имеет доступа к БД заметок/чатам**:
  он ходит только в этот API мониторинга.
- Инструменты агента: `get_overview(from,to)` (сводка: запросы, расход,
  токены, ошибки, ретраи, среднее/p95, модели, инструменты),
  `get_top_requests(from,to,sort=cost|duration)` (самые дорогие/медленные
  запросы), `get_tools(from,to)`, `query_metrics(PromQL,from,to,step)` для
  VictoriaMetrics.
- `query_metrics` получает от API мониторинга компактную сводку серий
  (`samples, min, max, min_at, max_at, first, last, changes`, до 120 точек)
  вместо сырого JSON VictoriaMetrics; шаг по умолчанию `30s`. В промпте
  агенту запрещено говорить «без просадок», если `min != max` или
  `changes > 0`.
- Сводка по расписанию: настройки в SQLite `/var/lib/note-ai-observer/observer.db`
  (`interval_minutes`, `reports_enabled`, `budget_daily_usd`, `next_report_at`).
  По умолчанию раз в 3 часа; сейчас на проде установлено раз в час командой
  в VK. Расписание и состояние переживают перезапуск observer и VPS.
- Команды в VK (от администратора): «присылай раз в 3 часа» / «каждые 30
  минут», «отключи/включи отчёты», «пришли отчёт сейчас», «бюджет 2 доллара
  в день», «покажи настройки»; свободный вопрос уходит LLM-агенту с
  инструментами мониторинга. Если периоды не указаны, берутся последние
  3 часа.
- Мгновенные алерты (проверка каждые 60 секунд): всплеск ошибок
  (`Errors >= 3` и доля ошибок `>= 20%` за 5 минут, кулдаун 30 минут) и
  превышение дневного бюджета (`CostUSD >= budget_daily_usd`, раз в день).
- Независимые health-check'и: `OBSERVER_HEALTH_URL`
  (`http://127.0.0.1:8080/healthz`) и `OBSERVER_NGINX_URL`
  (`https://<domain>/`). Observer проверяет их сам, не полагаясь на API
  мониторинга внутри Note AI: при падении шлёт в VK короткий алерт с URL,
  временем и командами диагностики, при восстановлении — сообщение о
  длительности простоя. Состояния `service_down_since` / `nginx_down_since`
  хранятся в SQLite, поэтому повторные тики не спамят. Пока сервис/nginx
  недоступны, LLM и инструменты не вызываются — сводка детерминированная и
  короткая (не длинный отчёт с ошибками инструментов).

## Проверка на проде

### Штатная работа и метрики

- Все шесть сервисов на VPS активны: `note-ai`, `note-ai-observer`, `nginx`,
  `victoriametrics`, `node-exporter`, `grafana`.
- `GET /healthz` — 200, модель `opencode-go/deepseek-v4.1-flash`; снаружи
  `/metrics`, `/api/v1/monitor/overview` — 404; `/grafana/api/health` — 200.
- Внутренний `overview` (последние 3 часа, до планового сбоя): 40 запросов,
  ошибок 0, стоимость `$0.02309`, токены 79 734 (prompt 74 039, completion
  5 695), среднее 2 932 мс, p95 6 797 мс; модели
  `deepseek-v4.1-flash` 32 запроса / `qwen3-embedding-8b` 8; инструменты
  `list_plans` 11, `search_notes` 6 и т.д.
- В Grafana и VictoriaMetrics доступны метрики Note AI и node_exporter;
  дашборд с 25 панелями провижинится из git.

### Намеренная поломка: остановка nginx

1. На VPS остановлен `nginx` в ~19:10:31 UTC.
2. Observer через 60-секундный тик обнаружил недоступность публичного URL
   (`dial tcp 87.247.142.229:443: connect: connection refused`,
   journal: `19:10:31.283Z nginx health check failed; sending outage alert`).
3. В тот же момент в VK ушёл алерт:
   > ⚠️ Nginx недоступен или не отвечает: проверка
   > https://87-247-142-229.sslip.io/ не прошла — … connection refused.
   > Недоступен с 18.12.2026 22:10 MSK (уже меньше минуты).
   > Note AI API при этом может быть доступен, но сайт и /api через nginx
   > сейчас не работают. Проверьте на VPS: systemctl status nginx; nginx -t;
   > journalctl -u nginx …; ss -ltnp | grep -E ':80|:443'
4. Через ~2 минуты nginx запущен обратно. Observer зафиксировал
   `19:12:31.727Z nginx health restored down_since=2026-12-18T19:10:31Z`,
   очистил состояние `nginx_down_since` и отправил в VK:
   > ✅ Nginx снова доступен. Проверка … снова отвечает 200. Недоступность
   > длилась 2 мин (с 18.12.2026 22:10 MSK).
5. Метрика в VictoriaMetrics подтверждает простой:
   `node_systemd_unit_state{job="node",name="nginx.service",state="active"}`
   — `1` до 19:10:30, `0` в 19:11:00 и 19:11:30, снова `1` с 19:12:00.
   На дашборде Grafana панель systemd-сервисов показывает провал.

Лог: `results/day33/nginx-outage.log` и `metrics-timeline.log`.

### Вопрос агенту по метрикам (до/после фикса)

Администратор написал боту в VK: **«что случилось с nginx за последний час?
проверь по метрикам»**.

- **До фикса** (19:54 UTC, ответ 19:55) агент ошибся: получил сырой JSON
  VictoriaMetrics, не заметил единственный `0` и написал, что
  `state="active"` всё время `1`, просадок нет, а nginx-специфичных метрик
  не существует. Это стало причиной доработки: мониторинговый API теперь
  отдаёт компактную сводку серий с `min/max/min_at/changes`, а промпт
  требует явно называть любые изменения.
- **После фикса** (20:11 UTC, ответ 20:12) агент корректно сходил в
  `query_metrics` и ответил:
  > «Коротко: nginx падал незадолго до начала часа и восстановился в
  > 19:12 UTC; внутри часа — стабильно active».
  В ответе приведены: `state="active"` min=0 в **19:11:00Z**, затем `1` с
  **19:12:00Z**; `state="failed"`=1 в 19:11:00Z, затем 0; `changes=1`.
  Дополнительно агент расширил окно на 3 часа, нашёл ещё один короткий
  эпизод `failed=1` в 18:36Z (21:36 MSK) и 0 к 18:38Z, проверил
  `note-ai.service` (`active=1`, изменений нет) и `up{job="note-ai"}=1` на
  всех 61 точках, после чего заключил, что сбой локален для nginx и
  рекомендовал смотреть `journalctl -u nginx` за 21:35–21:38 и 22:10–22:12
  MSK. Отдельно честно указал, что nginx-метрик запросов/5xx нет, поэтому
  причину по HTTP-метрикам nginx не проверить.

Полная переписка: `results/day33/vk-dialog.txt`. Таким образом, агент нашёл
проблему именно по метрикам (systemd-состояние nginx + `up` Note AI), не
стал выдумывать причину и явно отделил подтверждённые факты от отсутствующих
данных.

### Плановая сводка

Пример отчёта по расписанию (19:28 UTC): 2 запроса к моделям, ошибок,
отмен и ретраев 0, стоимость `$0.000577`, токены 2062 (prompt 2001,
completion 61), среднее 1892 мс, p95 2755 мс; самые дорогие/медленные
запросы — `ask` (`$0.00057638`, 2755 мс) и `embedding_index`
(`$0.00000068`, 1029 мс); доступность `up{job="note-ai"}` — 12 из 13 точек
`1`, одна `0` в 18:43Z (короткий провал). Сводка пришла в VK без участия
пользователя.

## Тесты и проверки

- `cd services/api && gofmt -l . && go vet ./... && go test ./...` — все
  пакеты зелёные (`agent`, `auth`, `embeddings`, `httpapi`, `llm`,
  `observer`, `planner`, `rag`, `search`, `store`).
- Добавлены тесты observer: команды/расписание/бюджет, разбор VK-сообщений,
  дедупликация алертов всплеска ошибок и бюджета, outage/recovery Note AI,
  outage/recovery nginx при живом API, `TestSummarizeMetricsSurfacesSingleDip`
  (один `0` среди единиц → min=0, min_at, changes=2) и пустой/ошибочный
  ответ метрик.
- Ansible: `ansible-playbook --syntax-check`, JSON дашборда, YAML workflow и
  OpenAPI валидируются; deploy-раннер применяет плейбук и проверяет
  healthcheck.
- Живые проверки на проде: deploy через GitHub Actions успешен; nginx
  останавливался намеренно, VK-алерты и восстановление получены; вопрос
  агенту повторён после деплоя фикса — ответ исправлен.

## Ограничения

- Канал доставки — только VK (через сообщество и Long Poll); Telegram и
  почта не используются. Администратор один (`VK_ADMIN_USER_ID`), остальные
  сообщения игнорируются.
- Мониторинг — VictoriaMetrics + node_exporter + Grafana; Prometheus,
  Langfuse и Sentry не разворачивались (на VPS 1 vCPU / 1 ГБ RAM / 15 ГБ
  диска они избыточны; nginx-запросы отдельными метриками не покрыты).
- Алёрты всплеска ошибок и бюджета проверяются observer по тику раз в 60 с;
  отдельного vmalert/Alertmanager нет. При падении самого observer алерты
  не уходят (systemd перезапускает его при необходимости).
- Сводка по расписанию и настройки хранятся в SQLite observer; при удалении
  `observer.db` сбросятся на значения по умолчанию.
- `query_metrics` намеренно ограничен компактной сводкой (до 120 точек на
  серию), чтобы модель не теряла аномалии в больших массивах; для точечного
  разбора доступен PromQL с `changes()/min_over_time()`.
- Стоимость считается по фиксированным ценам из env, а не по актуальному
  прайсу провайдера; при отсутствии usage в ответе токены оцениваются.
- Видео (`day33-note-ai.mp4`) в git не коммитится (`.gitignore`) и
  загружается в Drive вручную; отчёт, VK-транскрипт и логи коммитятся.
  Рядом с видео в отчёте зафиксированы длительность, разрешение и SHA-256.

## Файлы

- `results/day33/report.md` — этот отчёт.
- `results/day33/vk-dialog.txt` — переписка VK (алерты, отчёт, вопрос,
  ошибочный и исправленный ответы).
- `results/day33/metrics-timeline.log` — journal observer (без ключей VK) и
  точки VictoriaMetrics по nginx.
- `results/day33/nginx-outage.log` — лог живого теста остановки/запуска
  nginx на VPS.
- `results/day33/day33-note-ai.mp4` — видео (локально, не в git).
- Код: `services/api/internal/metrics/`, `telemetry/`, `monitor/`,
  `observer/`, `httpapi/monitor.go`, `deploy/ansible/` (playbook, шаблоны,
  dashboard), `.github/workflows/`.

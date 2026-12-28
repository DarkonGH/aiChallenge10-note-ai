# AGENTS.md — правила работы с репозиторием Note AI

Краткая шпаргалка для агентов и разработчиков. Пользовательская документация —
в [`README.md`](README.md).

## Структура

```text
services/api/            Go API: chi, SQLite (modernc, без CGO), SSE, LLM-клиент
  cmd/server/            точка входа
  internal/agent/        инструменты ИИ-агента (заметки/планы) и их валидация
  internal/auth/         argon2id-пароли, токены, валидация логина
  internal/config/       чтение переменных окружения
  internal/embeddings/   OpenAI-совместимый клиент /embeddings (Ollama bge-m3 / gateway qwen3-embedding-8b)
  internal/rag/          чанкинг заметок, note_chunks, гибридный RAG-поиск
  internal/httpapi/      роутер, middleware, заметки, планы, разбор фраз, ask-агент, /metrics
  internal/llm/          OpenAI-совместимый стриминговый клиент (текст + tool_calls)
  internal/metrics/      Prometheus-коллекторы, HTTP-middleware, /metrics
  internal/telemetry/    токены/стоимость/ретраи модельных запросов (model_calls)
  internal/monitor/      контракт внутреннего API мониторинга
  internal/observer/     агент-наблюдатель, VK Long Poll, расписание/алерты
  internal/planner/      эвристический разбор дат и извлечение JSON от LLM
  internal/search/       ранжирование заметок
  internal/store/        SQLite: пользователи, заметки, планы, pending_actions, note_chunks,
                         conversations/conversation_messages, миграции
packages/contracts/      openapi.yaml — источник правды для API и типов
packages/client-ts/      общий TS-клиент NoteAiClient и парсер SSE (веб + мобильный)
apps/web/                React 19 + Vite 7
apps/mobile/             Expo SDK 58 / React Native 0.88 (Android APK через EAS,
                         safe-area, expo-calendar, expo-speech-recognition,
                         expo-speech: голосовой ввод вопроса и озвучка ответа ИИ)
deploy/                  build-release.sh (релизный архив web + Go linux/amd64)
  ansible/               playbook.yml (теги provision и release), ansible.cfg
    templates/           note-ai.env.j2, note-ai.service.j2,
                         nginx.conf.j2, nginx-limits.conf.j2,
                         victoriametrics.*, node-exporter.service.j2,
                         grafana.ini.j2, grafana.env.j2, grafana.service.j2,
                         observer.env.j2, note-ai-observer.service.j2
    files/               note-ai-dashboard.json, grafana-datasource.yml,
                         grafana-dashboards.yml
.github/workflows/       ci.yml (тесты/сборка + артефакты),
                         build-release.yml (reusable сборка релиза),
                         deploy.yml (release-тег Ansible на push в main),
                         provision.yml (workflow_dispatch: провижининг + релиз),
                         mobile-release.yml (APK: artifact + GitHub Release на тег)
results/day31/           отчёт и артефакты Дня 31
```

## Команды

```bash
# Go: формат, vet, тесты
cd services/api && gofmt -w . && go vet ./... && go test ./...

# TypeScript: типы всех воркспейсов и сборка веба
npm run typecheck --workspaces
npm run build:web

# Релизный архив (web + Go linux/amd64): так же собирает deploy.yml
deploy/build-release.sh note-ai-release.tgz

# Проверка синтаксиса Ansible (локально нужен только ansible-core; сам деплой — в Actions)
brew install ansible
ansible-playbook --syntax-check deploy/ansible/playbook.yml

# Мобильный бандл без устройства
cd apps/mobile && npx expo export --platform android --output-dir /tmp/noteai-expo

# Локальный API с Ollama
cd services/api && LLM_BASE_URL=http://127.0.0.1:11434/v1 LLM_MODEL=qwen2.5:7b \
  NOTEAI_ADDR=127.0.0.1:8095 NOTEAI_DB=../../data/notes.db go run ./cmd/server
npm run dev:web          # http://127.0.0.1:5173, /api проксируется на :8095
```

## Правила

- **Не коммитить секреты:** `.env`, `data/`, `*.db*`, `user.session`, ключи и
  токены. Шаблоны — только `.env.example` с плейсхолдерами.
- **Не коммитить без явной просьбы пользователя.** Сначала показать изменения
  и дождаться команды.
- Язык документации, отчётов и пользовательских текстов — русский; код,
  идентификаторы и комментарии — на английском.
- Меняя API, сначала обновить `packages/contracts/openapi.yaml` и
  `packages/client-ts`, потом сервер и приложения.
- Любая логика заметок и планов должна быть **привязана к `user_id`**;
  чужие записи возвращают 404.
- Ключ LLM (`OPENAI_API_KEY`) живёт только на сервере; в клиенты не попадает.
- HTTP-ошибки — JSON `{"error": "..."}`.
- ИИ-агент (`/api/v1/ask`) работает через инструменты `internal/agent`:
  чтение выполняется сразу, изменяющие инструменты (`IsMutating`) — только
  после подтверждения через `POST /api/v1/ask/confirm` (запись в
  `pending_actions`: TTL 10 минут, одноразовая, привязана к `user_id`).
  События SSE: `context`, `tool_call`, `tool_result`, `confirm_required`,
  `delta`*, `done` | `error`. Не выполнять мутирующие инструменты до
  подтверждения и не отдавать чужие действия (404).
- Секреты и ключи моделей — только на сервере; `pending_actions.messages`
  не должны попадать в клиент целиком.
- Диалоги ИИ: каждый turn (user, assistant tool_calls, tool, финальный
  assistant) сохраняется в `conversation_messages` для текущего `user_id`;
  `GET /api/v1/conversations/{id}` отдаёт только user/assistant-сообщения.
  Чужие диалоги и `conversation_id` — 404. История для модели ограничена
  `NOTEAI_HISTORY_MESSAGES` (20) и `NOTEAI_HISTORY_CHARS` (12000). Новый
  вопрос в диалоге отменяет его старые `pending_actions`.
- Лимиты/очередь/бюджет: `internal/limits` — in-memory sliding/fixed окна
  пользователя (`NOTEAI_RATE_PER_MINUTE`/`DAY`), дневной бюджет по
  `model_calls.cost_usd` (`NOTEAI_DAILY_BUDGET_USD`), ограниченная очередь
  (`NOTEAI_QUEUE_CONCURRENCY`/`MAX_WAITING`/`WAIT_TIMEOUT`). Не выполнять
  дорогую работу при отказе лимита/бюджета/очереди: возвращать JSON с
  `error`-кодом, `message` и `Retry-After`; кэш-хиты не тратят бюджет.
  Модель: `LLM_ATTEMPT_TIMEOUT`/`LLM_MAX_ATTEMPTS`, повтор только до первого
  токена; SSE-ошибки через `llm.UserMessage`, не сырой `err.Error()`.
- RAG: при создании/обновлении заметки чанки переиндексируются
  (`rag.IndexNote`), при ошибке эмбеддингов старые чанки удаляются и поиск
  вернёт ошибку инструмента; при удалении заметки чанки удаляются. Чанки и
  поиск всегда фильтруются по `user_id`; эмбеддинги — `internal/embeddings`
  (dev `bge-m3`, prod `opencode-go/qwen3-embedding-8b`).
- Мониторинг: метрики только через `internal/metrics` с префиксом `noteai_`
  и низкокардинальными метками (без user_id/URL с id/токенов). `/metrics`
  доступен только локально; nginx отдаёт снаружи `404`. Стек —
  VictoriaMetrics + node_exporter + Grafana, разворачивается Ansible в теге
  `provision`; алертов/vmalert пока нет. Observer проверяет доступность
  напрямую через VictoriaMetrics (`OBSERVER_VM_URL`, по умолчанию
  `http://127.0.0.1:8428`, не через monitor API): note-ai — метрика
  `up{job="note-ai"}`, nginx — `node_systemd_unit_state{job="node",name="nginx.service",state="active"}`.
  HTTP 200 (`OBSERVER_HEALTH_URL` / `OBSERVER_NGINX_URL`) проверяется только
  после того, как метрика равна 1; при 0 HTTP не вызывается, при
  недоступности/пустой метрике — WARN и без алерта. Алерт отправляется после
  `OBSERVER_HEALTH_FAIL_THRESHOLD` (по умолчанию 3) подряд плохих проверок,
  VK-алерт один раз и сообщение о восстановлении; состояние
  `service_down_since`/`nginx_down_since` и счётчики — в `observer.db`; в
  простое LLM/инструменты не вызываются. Ошибки LLM классифицируются без
  утечки ключа/сырого тела провайдера (нет ключа/ключ отклонён 401/403,
  оплата/квота 402/429, 5xx, таймаут/сеть): observer шлёт один VK-алерт
  `LLM недоступна` (повтор не чаще `AlertCooldown`), сохраняет
  `llm_down_since`/`llm_last_alert_at`, а после успешного вызова — одно
  сообщение `LLM снова доступна`; сводка без LLM содержит строку
  `⚠️ Сводка сформирована без LLM: <причина>`, свободный вопрос — причину.
  Адаптивное расписание: VK-фраза «если данных нет присылай раз в 6ч а если
  есть нагрузка то раз в 2ч» включает `adaptive_enabled` (idle/busy минуты в
  `observer.db`); при запросах в окне алертов/отчётном периоде интервал
  сокращается до busy (2ч), без запросов — idle (6ч); ручной интервал
  выключает адаптивность. Короткие формы вроде «раз в 4ч», «раз в день»,
  «еженедельно» поддержаны; свободный вопрос получает текущие настройки
  observer в промпте. У агента observer есть инструменты `get_schedule` и
  `set_schedule` (изменения логируются old/new с source): он может менять
  интервал (1..10080 мин), адаптивный режим, idle/busy и `reports_enabled`.
  Изменения расписания из regex-команд и агента идут через общий
  `applyScheduleUpdate`. Так же независимо проверяется nginx по
  `OBSERVER_NGINX_URL` (пусто — проверка выключена): алерты/восстановление с
  состоянием `nginx_down_since` и детерминированная сводка без LLM. В Grafana
  есть панель доступности systemd-юнитов `note-ai.service`/`nginx.service`
  (`node_systemd_unit_state`).
- Инструмент observer `query_metrics` возвращает не сырой ответ VM, а
  сводку серий (`samples`, `min/max`, `min_at/max_at`, `first/last`,
  `changes`, до 120 точек); шаг по умолчанию `30s`, а промпт требует
  упоминать `min<max`/`changes>0` (например, `0` у `state="active"` или
  `up`). Ошибки инструмента не замалчивать и цифры не выдумывать.

## Особенности окружения

- Репозиторий на GitHub использует **SHA-256 object format**; локальная копия
  тоже переинициализирована с `--object-format=sha256`. Не пересоздавайте
  репозиторий с SHA-1 — push будет отклонён.
- Поэтому в GitHub Actions используются свежие мажоры:
  `actions/checkout@v7`, `actions/setup-go@v7`, `actions/setup-node@v7`,
  `actions/upload-artifact@v7`, `actions/download-artifact@v8`.
  `checkout@v4` на SHA-256-репозиториях падает.
- Go в `services/api/go.mod` требует **1.26**; в workflow `go-version: "1.26"`.
- Путь с символом `#` (`aiChallenge#10`) ломает Vite/Rollup — проект живёт в
  `/Users/dpetrov/aiChallenge#10/note-ai`.
- Деплой и провижининг VPS — **только через Ansible из GitHub Actions**
  (`deploy/ansible/playbook.yml`, теги `provision` и `release`); локальных
  скриптов провижининга нет.
  - `build-release.yml` (reusable): Go-тесты, `npm ci`,
    `deploy/build-release.sh note-ai-release.tgz`, artifact `release`.
  - `deploy.yml` (push в `main` / `workflow_dispatch`): `--tags provision,release`
    с полным набором секретов и переменных — идемпотентно применяет конфиг
    (`/opt/note-ai/.env`, systemd, nginx), затем копирует архив, распаковывает
    в `/opt/note-ai`, перезапускает `note-ai`, проверяет `/healthz` локально
    и по HTTPS.
  - `provision.yml` (`workflow_dispatch`, input `domain`): тот же
    `--tags provision,release` — для первого подъёма или пересоздания VPS
    (пакеты nginx/certbot, пользователь `noteai`, каталоги, systemd-юнит,
    nginx + TLS через двухфазный certbot webroot).
  - Секреты: `VPS_HOST`, `VPS_USER`, `VPS_SSH_KEY`, `OPENAI_API_KEY`,
    `NOTEAI_REGISTRATION_CODE`, `EXPO_TOKEN`, `NOTEAI_DOMAIN` (домен для
    nginx/certbot; входной параметр `domain` в `provision` его переопределяет),
    `GRAFANA_ADMIN_PASSWORD` (пишется в `/etc/grafana/grafana.env`, 0600);
    переменные: `LLM_BASE_URL`, `LLM_MODEL`, `LLM_EXTRA_HEADERS`,
    `LLM_CHEAP_MODEL` (по умолчанию `opencode-go/hy4-flash`),
    `LLM_INPUT_PRICE_PER_1M`/`LLM_OUTPUT_PRICE_PER_1M` (0.12/0.48),
    `LLM_CHEAP_INPUT_PRICE_PER_1M`/`LLM_CHEAP_OUTPUT_PRICE_PER_1M` (0.07/0.281),
    `NOTEAI_RATE_PER_MINUTE`/`NOTEAI_RATE_PER_DAY` (20/500), `NOTEAI_DAILY_BUDGET_USD` (1.0),
    `NOTEAI_QUEUE_CONCURRENCY`/`NOTEAI_QUEUE_MAX_WAITING`/`NOTEAI_QUEUE_WAIT_TIMEOUT` (4/20/15s),
    `LLM_ATTEMPT_TIMEOUT`/`LLM_MAX_ATTEMPTS` (30s/3),
    `EMBEDDING_BASE_URL` (по умолчанию `LLM_BASE_URL`), `EMBEDDING_MODEL`
    (по умолчанию `opencode-go/qwen3-embedding-8b`).
  - Домен в workflow и плейбуке не хардкодится: плейбук падает на assert,
    если `domain`/`NOTEAI_DOMAIN` пустой.
  - Секреты читаются `lookup('env', ...)` на раннере и пишутся только в
    `/opt/note-ai/.env` или `/etc/grafana/grafana.env` (0600, `no_log: true`);
    в git/логи не попадают.
  - Мониторинг каталоги/юниты: `/etc/victoriametrics`, `/var/lib/victoriametrics`,
    `/opt/victoriametrics-<version>`, `/opt/node_exporter-<version>`,
    `/opt/grafana-<version>`, `/etc/grafana`, `/var/lib/grafana`,
    `/var/log/grafana`; Grafana доступна через nginx на `/grafana/`.
  - Шаблоны nginx/юнита — в `deploy/ansible/templates/`; старых статических
    `deploy/nginx.conf`, `deploy/note-ai.service`, `bootstrap.sh`, `provision.sh` нет.
- APK собирается в `.github/workflows/mobile-release.yml` (EAS local с
  `EXPO_TOKEN`), артефакт `note-ai-v<version>.apk`; на тег `mobile-v*` —
  GitHub Release, но только если тег равен `mobile-v<expo.version>` из
  `apps/mobile/app.json` (иначе workflow падает). EAS требует `EAS_NO_VCS=1`
  из-за SHA-256 репозитория.
- Переменные на VPS — в `/opt/note-ai/.env` (systemd `EnvironmentFile`):
  **без префикса `export`**.

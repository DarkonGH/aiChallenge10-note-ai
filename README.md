# Note AI — заметки с ассистентом

📱 **Android APK:** [скачать последний релиз](https://github.com/DarkonGH/aiChallenge10-note-ai/releases/latest) · [прямая ссылка на APK v0.1.1](https://github.com/DarkonGH/aiChallenge10-note-ai/releases/download/mobile-v0.1.1/note-ai-v0.1.1.apk)

Свой сервис с нуля для Дня 31: личные заметки и планы с ИИ-агентом, который
отвечает на вопросы **по вашим заметкам и планам**, сам выбирает инструменты
(искать, фильтровать, считать, создавать, изменять, удалять) и присылает ответ
потоком. Изменения агент выполняет только после подтверждения пользователя.
Пользователей может быть несколько (например, `denis` и `lena`), у каждого свои
заметки и планы.

Сервис состоит из трёх слоёв в одной монорепе:

| Слой | Где | Стек |
|---|---|---|
| Бэкенд + API | `services/api` | Go 1.26, chi, SQLite (modernc, без CGO), SSE |
| Веб | `apps/web` | React 19, Vite 7, TypeScript |
| Мобильное приложение | `apps/mobile` | Expo SDK 58 / React Native 0.88, Android APK |
| Общий клиент API | `packages/client-ts` | TypeScript-клиент + парсер SSE |
| Общий контракт | `packages/contracts` | OpenAPI 3.1 (`openapi.yaml`) |
| Инфраструктура | `deploy`, `.github/workflows` | Ansible, nginx, systemd, GitHub Actions → VPS |
| Мониторинг | VictoriaMetrics, node_exporter, Grafana | systemd на VPS, дашборд `/grafana/` |

```text
                 общий контракт: packages/contracts/openapi.yaml
                                      │
             ┌────────────────────────┴────────────────────────┐
             ▼                                                 ▼
   apps/web (React/Vite)                        apps/mobile (Expo/RN)
             └──────────────► packages/client-ts ◄──────────────┘
                               (типы, NoteAiClient, SSE)
                                      │  HTTPS / SSE
                                      ▼
                        services/api (Go + SQLite)
                                      │  OpenAI-compatible stream
                                      ▼
                     LLM: opencode.ai (prod) / Ollama (dev)
```

Один и тот же `NoteAiClient` из `packages/client-ts` используют и веб, и
мобильное приложение: вход и регистрация, CRUD заметок и планов, разбор
фразы в план, health и стриминговые `ask()` / `confirmAction()` с событиями
агента (`tool_call`, `tool_result`, `confirm_required`).

## Пользователи и вход

- Вход по **логину и паролю** прямо в приложении — без email и Telegram.
- Логин: 3–32 символа, строчные латинские буквы, цифры, `_`, `.`, `-`.
- Пароль: от 6 символов, на сервере хранится только argon2id-хеш.
- После входа сервер выдаёт токен; веб хранит его в `localStorage`
  (`noteai.token`), мобильное приложение — в `expo-secure-store`.
  Повторный вход выпускает новый токен и отзывает старый.
- Заметки и планы принадлежат пользователю: чужие записи не видны (404).
- Режим регистрации задаётся `NOTEAI_REGISTRATION`:
  - `open` — регистрация всем (по умолчанию локально);
  - `code` — нужен код приглашения `NOTEAI_REGISTRATION_CODE` (рекомендуется
    для VPS: ты регистрируешься сам и отдаёшь код жене);
  - `closed` — новые пользователи не регистрируются.
- Если в старой базе были заметки без владельца (`user_id = 0`), первый
  зарегистрированный пользователь забирает их себе.

## Планы и календарь

- На вкладке «Планы» (веб и мобильное приложение) можно написать обычной
  фразой: «записался к стоматологу в среду в 14:00».
- В мобильном приложении поле фразы многострочное, с кнопкой «🎙 Микрофон»:
  речь распознаётся (`expo-speech-recognition`, `ru-RU`, промежуточные
  результаты видны прямо в поле) и её можно поправить перед разбором.
  Если сервис распознавания недоступен, остаётся микрофон клавиатуры.
- Сервер (`POST /api/v1/plans/parse`) просит модель вернуть строгий JSON
  `{title, due_at}`; относительные даты («завтра», «через неделю», «в среду»)
  считаются от текущего времени в `NOTEAI_DEFAULT_TZ` (`Europe/Moscow`).
  Если модель недоступна или ответила не по формату, включается
  эвристический разбор дат на Go — план всё равно будет создан.
- Черновик показывается пользователю на подтверждение: можно поправить
  название и время, после чего он сохраняется через `POST /api/v1/plans`.
- Список планов сгруппирован по дням (Сегодня / Завтра / дата), есть отметка
  «выполнено» и удаление.
- Кнопка «В календарь»:
  - веб скачивает `.ics`-файл с событием на 1 час и напоминанием за 1 час;
  - мобильное приложение добавляет событие в системный календарь телефона
    через `expo-calendar` (запрос разрешений, напоминание за 1 час).

## Сквозная работа с ИИ (агент с инструментами)

1. Пользователь задаёт вопрос в веб-интерфейсе или в мобильном приложении.
2. Клиент отправляет `POST /api/v1/ask` и читает ответ как SSE-поток.
   Диалог хранится на сервере: Turn (вопрос, вызовы инструментов, результаты и
   финальный ответ) пишется в `conversations`/`conversation_messages` для
   текущего `user_id`. Чтобы продолжить диалог, клиент передаёт
   `conversation_id`, и сервер подмешивает последние
   `NOTEAI_HISTORY_MESSAGES` сообщений (не более `NOTEAI_HISTORY_CHARS`
   символов) перед новым вопросом. Без `conversation_id` создаётся новый
   диалог, его id приходит в событии `context`. Поэтому веб и телефон под одним
   аккаунтом видят одну историю, она переживает перезагрузку и перезапуск
   сервера. Кнопка «Новый диалог» начинает разговор с чистого листа.
3. Go-сервер (`internal/agent`) отдаёт модели набор инструментов над заметками
   и планами пользователя: `search_notes`, `get_note`, `list_plans`, `count`,
   `create_note`, `update_note`, `delete_note`, `create_plan`, `update_plan`,
   `delete_plan`. Результат каждого вызова привязан к `user_id`.
   `search_notes` — это **RAG**: заметки режутся на чанки, для каждого считается
   эмбеддинг (`internal/embeddings`, `internal/rag`) и хранится в SQLite
   (`note_chunks`); запрос пользователя тоже переводится в вектор, после чего
   гибридный скор (косинус + лексическое пересечение) выбирает лучшие
   фрагменты с `note_id`, сниппетом и score. Локально используется Ollama
   `bge-m3`, в продакшене — `opencode-go/qwen3-embedding-8b` через тот же
   шлюз. Чанки пересобираются при изменении заметки, удаляются вместе с ней,
   а при ошибке эмбеддингов инструмент возвращает ошибку (модель сообщает
   о проблеме, а не выдумывает ответ).
4. Модель сама выбирает инструмент и аргументы. Инструменты чтения выполняются
   сразу, результат возвращается модели в диалог. Изменяющие инструменты
   выполняются **только после подтверждения**: сервер сохраняет действие
   (`pending_actions`, TTL 10 минут, одноразовое, только для своего
   пользователя), отправляет событие `confirm_required` и закрывает поток.
   Пользователь нажимает «Подтвердить» или «Отменить» — клиент вызывает
   `POST /api/v1/ask/confirm`, а поток продолжается с результатом действия.
   Действие привязано к диалогу; новый вопрос в том же диалоге отменяет
   устаревшее подтверждение (его повторная отправка вернёт `409`).
5. События потока: `context`, `tool_call`, `tool_result`, `confirm_required`,
   много `delta` с текстом ответа, `done` (или `error`). Веб и мобильное
   приложение показывают шаги агента и карточку подтверждения; кнопка «Стоп»
   обрывает запрос через `AbortController`.

Тот же ИИ используется и во втором сценарии: `POST /api/v1/plans/parse`
превращает фразу в название и дату плана. API-ключ модели хранится только на
сервере (`.env`), в веб- и мобильный клиент он не попадает.

## Быстрый старт (локально)

Нужны Go 1.26+, Node 22+, Ollama с моделью `qwen2.5:7b` (или облачный ключ).

```bash
# API на http://127.0.0.1:8095, модель — локальная Ollama
cd services/api
LLM_BASE_URL=http://127.0.0.1:11434/v1 LLM_MODEL=qwen2.5:7b \
  NOTEAI_ADDR=127.0.0.1:8095 NOTEAI_DB=../../data/notes.db go run ./cmd/server
```

Во втором терминале:

```bash
npm install
npm run dev:web        # http://127.0.0.1:5173, /api проксируется на :8095
```

Мобильное приложение:

```bash
cd apps/mobile
EXPO_PUBLIC_API_URL=http://<IP-машины>:8095 npx expo start
```

Для Android-эмулятора адрес хоста — `http://10.0.2.2:8095`.

## Переменные окружения

Полный список — в [`.env.example`](.env.example). Ключевые:

| Переменная | По умолчанию | Назначение |
|---|---|---|
| `NOTEAI_ADDR` | `:8080` | адрес API |
| `NOTEAI_DB` | `data/notes.db` | файл SQLite |
| `NOTEAI_API_TOKEN` | пусто | dev-токен в обход пользователей (`user_id = 0`); пусто — выключен |
| `NOTEAI_REGISTRATION` | `open` | режим регистрации: `open`, `code`, `closed` |
| `NOTEAI_REGISTRATION_CODE` | пусто | код приглашения для режима `code` |
| `NOTEAI_DEFAULT_TZ` | `Europe/Moscow` | часовой пояс разбора дат в планах |
| `LLM_BASE_URL` | `http://127.0.0.1:11434/v1` | OpenAI-совместимый endpoint |
| `LLM_MODEL` | `qwen2.5:7b` | основная модель для сложных запросов и изменений |
| `LLM_CHEAP_MODEL` | пусто | дешёвая модель для разбора планов и простых вопросов (прод: `opencode-go/hy4-flash`) |
| `LLM_INPUT_PRICE_PER_1M` / `LLM_OUTPUT_PRICE_PER_1M` | `0.12` / `0.48` | оценка цены основной модели, USD/1M |
| `LLM_CHEAP_INPUT_PRICE_PER_1M` / `LLM_CHEAP_OUTPUT_PRICE_PER_1M` | `0.07` / `0.281` | оценка цены дешёвой модели, USD/1M |
| `OPENAI_API_KEY` | — | ключ провайдера (только на сервере) |
| `LLM_EXTRA_HEADERS` | — | доп. заголовки шлюза: `Name: value; ...` |
| `EMBEDDING_BASE_URL` | как `LLM_BASE_URL` | endpoint эмбеддингов для RAG |
| `EMBEDDING_MODEL` | `bge-m3` | модель эмбеддингов (прод: `opencode-go/qwen3-embedding-8b`) |
| `EMBEDDING_API_KEY` | как `OPENAI_API_KEY` | ключ эмбеддингов |
| `EMBEDDING_EXTRA_HEADERS` | как `LLM_EXTRA_HEADERS` | доп. заголовки шлюза для эмбеддингов |
| `NOTEAI_CONTEXT_NOTES` / `NOTEAI_CONTEXT_CHARS` | `5` / `6000` | размер контекста (legacy) |
| `NOTEAI_HISTORY_MESSAGES` / `NOTEAI_HISTORY_CHARS` | `20` / `12000` | окно истории диалога ИИ (сообщений / символов) |
| `NOTEAI_REQUEST_TIMEOUT` | `120s` | общий таймаут запроса к модели |
| `NOTEAI_RATE_PER_MINUTE` | `20` | лимит запросов на пользователя в минуту (0 — выкл.) |
| `NOTEAI_RATE_PER_DAY` | `500` | дневной лимит запросов на пользователя (0 — выкл.) |
| `NOTEAI_DAILY_BUDGET_USD` | `1.0` | дневной бюджет сервиса на модели, USD (0 — выкл.) |
| `NOTEAI_QUEUE_CONCURRENCY` | `4` | одновременных обращений к модели (0 — без очереди) |
| `NOTEAI_QUEUE_MAX_WAITING` | `20` | максимум ожидающих в очереди |
| `NOTEAI_QUEUE_WAIT_TIMEOUT` | `15s` | сколько ждать свободный слот |
| `LLM_ATTEMPT_TIMEOUT` | `30s` | таймаут одной попытки к модели |
| `LLM_MAX_ATTEMPTS` | `3` | всего попыток (ретрай после таймаута/5xx/429 до первого токена) |

Локально используется Ollama (`qwen2.5:7b`), в продакшене — DeepSeek через
`https://opencode.ai/inference/openai/v1` с обязательным заголовком
`x-opencode-session` (задаётся в `LLM_EXTRA_HEADERS`).

## API

Контракт: [`packages/contracts/openapi.yaml`](packages/contracts/openapi.yaml).

| Метод | Путь | Что делает |
|---|---|---|
| `GET` | `/healthz` | статус, модель, время |
| `POST` | `/api/v1/auth/register` | регистрация по логину и паролю (опц. код) |
| `POST` | `/api/v1/auth/login` | вход, новый токен |
| `GET` | `/api/v1/me` | текущий пользователь |
| `GET` | `/api/v1/notes?q=&limit=` | список/поиск заметок |
| `POST` | `/api/v1/notes` | создать заметку |
| `GET`/`PATCH`/`DELETE` | `/api/v1/notes/{id}` | чтение/правка/удаление |
| `GET` | `/api/v1/plans?from=&to=` | список планов |
| `POST` | `/api/v1/plans` | создать план |
| `POST` | `/api/v1/plans/parse` | разобрать фразу в черновик плана |
| `GET`/`PATCH`/`DELETE` | `/api/v1/plans/{id}` | чтение/правка/удаление |
| `GET` | `/api/v1/conversations` | список диалогов ИИ (свежие сверху) |
| `POST` | `/api/v1/conversations` | создать пустой диалог |
| `GET`/`DELETE` | `/api/v1/conversations/{id}` | история сообщений / удалить диалог |
| `POST` | `/api/v1/ask` | вопрос ИИ-агенту (`conversation_id` — продолжить диалог; SSE) |
| `POST` | `/api/v1/ask/confirm` | подтвердить/отменить изменяющее действие, продолжить SSE |

Все методы, кроме `healthz`, `auth/register` и `auth/login`, требуют
`Authorization: Bearer <токен>`.

Пример стрима:

```bash
TOKEN=$(curl -sS -X POST http://127.0.0.1:8095/api/v1/auth/register \
  -H 'content-type: application/json' \
  -d '{"handle":"denis","password":"secret123"}' | python3 -c 'import sys,json;print(json.load(sys.stdin)["token"])')

curl -N -X POST http://127.0.0.1:8095/api/v1/ask \
  -H "authorization: Bearer $TOKEN" \
  -H 'content-type: application/json' \
  -d '{"question":"Что у меня на этой неделе?"}'

event: context
data: {"conversation_id":1,"model":"qwen2.5:7b","note_ids":[],"notes":2,"plans":1}

event: tool_call
data: {"id":"call_1","name":"list_plans","arguments":{"status":"upcoming"}}

event: tool_result
data: {"id":"call_1","name":"list_plans","ok":true,"result":{"count":1,"plans":[...]}}

event: delta
data: {"text":"В среду в 14:00 — стоматолог."}

event: done
data: {"elapsed_ms":3400,"chars":42,"notes":2,"plans":1}
```

## Тесты

```bash
# Go: store, agent-инструменты, LLM-клиент, HTTP API (SSE, агент и подтверждения)
npm run test:api

# TypeScript: типы всех воркспейсов
npm run typecheck

# Сборка веба
npm run build:web

# Проверка бандла мобильного приложения (Metro, без устройства)
cd apps/mobile && npx expo export --platform android --output-dir /tmp/noteai-expo
```

## Мобильное приложение (APK)

Expo Go не используется — собирается нативный APK через EAS Build.
APK собирается автоматически в CI (`.github/workflows/mobile-release.yml`):

- push в `main` с изменениями `apps/mobile/**` или `packages/client-ts/**` —
  artifact `note-ai-apk-v<version>` (APK + `SHA256SUMS`);
- тег `mobile-v*` — дополнительно GitHub Release с APK; имя тега обязано
  совпадать с `mobile-v<expo.version>` из `app.json`, иначе сборка падает;
- ручной запуск — `workflow_dispatch`.

Для сборки в GitHub нужен секрет репозитория `EXPO_TOKEN`
(expo.dev → Settings → Access Tokens, владелец проекта `noteai`).
Версия APK берётся из `apps/mobile/app.json` (`expo.version`, `android.versionCode`).

Локальная сборка (нужны JDK 17 и Android SDK):

```bash
cd apps/mobile
EAS_NO_VCS=1 npx --yes eas-cli@latest build -p android --profile preview --local \
  --non-interactive --output ../../artifacts/note-ai-v$(node -p "require('./app.json').expo.version").apk
# вариант в облаке EAS:
eas build -p android --profile preview
```

`EAS_NO_VCS=1` нужен, потому что репозиторий на GitHub в SHA-256 формате:
EAS ожидает 40-символьный git-хеш и без флага падает.
`eas.json` с профилем `preview` лежит в `apps/mobile`; адрес прод-API
прописан в `eas.json` (`EXPO_PUBLIC_API_URL`). Логин и пароль вводятся
уже в приложении; `EXPO_PUBLIC_API_TOKEN` нужен только для dev-обхода
авторизации. Для добавления планов в календарь приложение попросит
разрешение на доступ к календарю, для голосового ввода планов — на микрофон
и распознавание речи. Нижние элементы (кнопка «＋», поле вопроса, модальные
окна, списки) учитывают системную навигационную панель Android через
`react-native-safe-area-context`.

## Деплой на VPS

VPS: `87.247.142.229` (Ubuntu 26.04, 1 vCPU / 1 GB RAM + swap), публичный
адрес `https://87-247-142-229.sslip.io` (sslip.io резолвится в IP; хост
провайдера `rypgaqzj.serv-dns.ru` в DNS не резолвился). Ollama туда не
влезает, поэтому в продакшене используется облачная модель.

```
/opt/note-ai/
├── note-ai          # бинарь linux/amd64
├── web/             # собранный React
├── data/notes.db    # SQLite
└── .env             # ключи и настройки (chmod 600, только на сервере)
```

### Провижининг и деплой через Ansible

Вся работа с сервером идёт **только из GitHub Actions** — локальные скрипты
подготовки не нужны. Плейбук `deploy/ansible/playbook.yml` с тегами
`provision` и `release` и шаблонами в `deploy/ansible/templates/`:

- `note-ai.env.j2` — `/opt/note-ai/.env` (0600, `no_log`, значения из секретов
  и переменных GitHub Actions);
- `note-ai.service.j2` — systemd-юнит `note-ai`;
- `nginx.conf.j2` — сайт nginx: статика `/opt/note-ai/web`, прокси `/api/` и
  `/healthz` на `127.0.0.1:8080`, HTTPS-конфиг и ACME-локация;
- `nginx-limits.conf.j2` — `map` и `limit_req` зоны для чувствительных ручек,
  а также `map` для WebSocket-апгрейда Grafana Live;
- `victoriametrics.service.j2`, `victoriametrics.scrape.yml.j2`,
  `node-exporter.service.j2`, `grafana.service.j2`, `grafana.ini.j2`,
  `grafana.env.j2` — мониторинг (см. раздел «Мониторинг»);
- `deploy/ansible/files/note-ai-dashboard.json` и YAML-провижининг datasource
  и дашбордов Grafana.

Первый подъём или пересоздание VPS — workflow **`provision`**
(Actions → `provision` → Run workflow). Он собирает релиз
(`build-release.yml` → `deploy/build-release.sh`) и запускает Ansible с
тегами `provision,release`:

1. ставит `nginx`, `certbot`, `python3-certbot-nginx`, `curl`, `ca-certificates`;
2. создаёт системного пользователя `noteai`, каталоги `/opt/note-ai/{data,web}`
   и `/var/www/letsencrypt`;
3. рендерит `/opt/note-ai/.env` из секретов `OPENAI_API_KEY`,
   `NOTEAI_REGISTRATION_CODE` и переменных `LLM_*`, `EMBEDDING_*`
   (в git и логи не попадают);
4. ставит systemd-юнит `note-ai`, сайт nginx и лимиты, удаляет дефолтный сайт;
5. если сертификата Let's Encrypt ещё нет: рендерит HTTP-конфиг с ACME-локацией,
   выпускает сертификат `certbot certonly --webroot`, затем рендерит HTTPS-конфиг
   с редиректом HTTP → HTTPS; если сертификат уже есть — сразу HTTPS;
6. ставит и настраивает мониторинг на том же VPS: VictoriaMetrics
   single-node (`127.0.0.1:8428`), `node_exporter` (`127.0.0.1:9100`),
   Grafana (`127.0.0.1:3000`, HTTPS-подпуть `/grafana/`), провижинит
   datasource и дашборд, ждёт healthcheck'и и проверяет, что `/metrics`
   снаружи отдаёт `404`;
7. копирует и распаковывает релиз в `/opt/note-ai`, перезапускает `note-ai` и
   проверяет `/healthz` локально и по публичному HTTPS-адресу.

Плейбук идемпотентен: повторный запуск не перевыпускает сертификат и
сохраняет данные в `/opt/note-ai/data/notes.db`. Домен в репозитории не
хранится: он задаётся секретом `NOTEAI_DOMAIN` (в текущем деплое —
`87-247-142-229.sslip.io`, sslip.io резолвится в IP VPS). При ручном запуске
`provision` домен можно переопределить входным параметром `domain`.

Автодеплой — workflow **`deploy`** (push в `main` или `workflow_dispatch`):
вызывает переиспользуемый `build-release.yml` (Go-тесты, `npm ci`, сборка веба
и статического бинаря `linux/amd64` в `note-ai-release.tgz`), затем запускает
Ansible с тегами `provision,release`: идемпотентно приводит VPS к плейбуку
(включая актуальный `.env` из секретов и переменных), копирует архив,
распаковывает в `/opt/note-ai`, выставляет владельца `noteai`, перезапускает
`note-ai` и ждёт `/healthz` локально и по HTTPS. Изменение конфига или
шаблонов применяется на каждом релизе; если всё уже совпадает, Ansible ничего
не меняет.

Секреты и переменные репозитория (Settings → Secrets and variables → Actions):

| Тип | Имя | Значение |
|---|---|---|
| Secret | `VPS_HOST` | IP VPS (`87.247.142.229`) |
| Secret | `VPS_USER` | пользователь с SSH-доступом (`root`) |
| Secret | `VPS_SSH_KEY` | приватный ed25519-ключ для входа на VPS |
| Secret | `OPENAI_API_KEY` | ключ облачной модели (пишется только в `.env` на VPS) |
| Secret | `NOTEAI_REGISTRATION_CODE` | код приглашения для регистрации (`code`-режим) |
| Secret | `EXPO_TOKEN` | токен expo.dev для сборки APK в `mobile-release.yml` |
| Secret | `NOTEAI_DOMAIN` | домен для nginx, certbot и healthcheck (`87-247-142-229.sslip.io`) |
| Secret | `GRAFANA_ADMIN_PASSWORD` | пароль администратора Grafana (`admin`), пишется только в `/etc/grafana/grafana.env` (0600) |
| Secret | `VK_GROUP_TOKEN` | токен сообщества VK с правами сообщений и Long Poll (для observer-бота) |
| Secret | `VK_GROUP_ID` | id сообщества VK |
| Secret | `VK_ADMIN_USER_ID` | id пользователя VK, которому разрешено общаться с observer-ботом |
| Variable | `LLM_BASE_URL` | `https://opencode.ai/inference/openai/v1` |
| Variable | `LLM_MODEL` | `opencode-go/deepseek-v4.1-flash` |
| Variable | `LLM_CHEAP_MODEL` | `opencode-go/hy4-flash` — разбор планов и простые вопросы |
| Variable | `LLM_EXTRA_HEADERS` | `x-opencode-session: note-ai` |
| Variable | `EMBEDDING_BASE_URL` | необязательно; по умолчанию `LLM_BASE_URL` |
| Variable | `EMBEDDING_MODEL` | необязательно; по умолчанию `opencode-go/qwen3-embedding-8b` |
| Variable | `LLM_INPUT_PRICE_PER_1M` | необязательно; оценка цены input-токенов основной модели, по умолчанию `0.12` USD/1M |
| Variable | `LLM_OUTPUT_PRICE_PER_1M` | необязательно; оценка цены output-токенов основной модели, по умолчанию `0.48` USD/1M |
| Variable | `LLM_CHEAP_INPUT_PRICE_PER_1M` | необязательно; по умолчанию `0.07` USD/1M |
| Variable | `LLM_CHEAP_OUTPUT_PRICE_PER_1M` | необязательно; по умолчанию `0.281` USD/1M |
| Variable | `NOTEAI_RATE_PER_MINUTE` / `NOTEAI_RATE_PER_DAY` | лимиты пользователя (по умолчанию `20` / `500`) |
| Variable | `NOTEAI_DAILY_BUDGET_USD` | дневной бюджет сервиса, по умолчанию `1.0` USD |
| Variable | `NOTEAI_QUEUE_CONCURRENCY` / `NOTEAI_QUEUE_MAX_WAITING` / `NOTEAI_QUEUE_WAIT_TIMEOUT` | очередь: `4` / `20` / `15s` |
| Variable | `LLM_ATTEMPT_TIMEOUT` / `LLM_MAX_ATTEMPTS` | таймаут попытки и число попыток: `30s` / `3` |
| Variable | `EMBEDDING_PRICE_PER_1M` | необязательно; оценка цены эмбеддингов, по умолчанию `0.02` USD/1M |

Ключ облачной модели и остальные переменные живут только в
`/opt/note-ai/.env` на VPS; в репозитории их нет (проверяется по истории git).
Шаблон — `.env.example` с плейсхолдерами.

nginx (`deploy/ansible/templates/nginx.conf.j2`) отдаёт статику веба и
проксирует `/api/*` и `/healthz` на `127.0.0.1:8080` с `proxy_buffering off`,
чтобы SSE не буферизовался (плюс бэкенд отдаёт `X-Accel-Buffering: no`).
HTTPS — сертификат Let's Encrypt (webroot, автопродление `certbot.timer`).

Безопасность на прокси (`nginx.conf.j2`, `nginx-limits.conf.j2`):

- `server_tokens off`, `client_max_body_size 1m`;
- заголовки `X-Content-Type-Options`, `X-Frame-Options`, `Referrer-Policy`,
  `Permissions-Policy`, CSP и HSTS;
- `limit_req` по IP: `5r/m` на `/api/v1/auth/login|register`, `20r/m` на
  `/api/v1/plans/parse`, ответ при превышении — `429`;
- `/metrics` и внутренний API мониторинга `/api/v1/monitor/*` снаружи закрыты
  (`404` в nginx), их использует только локальный observer; порты `8428`,
  `9100`, `3000` слушают только `127.0.0.1`.

### Мониторинг

Стек поднимается автоматически тем же Ansible-плейбуком (тег `provision`,
то есть на каждом push в `main` и при ручном запуске `provision`):

- **Приложение** отдаёт Prometheus-метрики на `GET /metrics` локально
  (`127.0.0.1:8080`): HTTP-запросы/ошибки/задержки по маршрутам, запуски
  ИИ-агента и стриминговые дельты, вызовы инструментов, подтверждения,
  pending-действия, запросы к LLM и эмбеддингам, **токены, оценка стоимости,
  ретраи и ошибки по моделям**, RAG-поиск/индексация, Go/process-метрики.
  Каждый запрос к модели (LLM/эмбеддинги) сохраняется в SQLite `model_calls`
  (токены, стоимость, длительность, исход, число попыток, `run_id`), вызовы
  инструментов — в `tool_calls`. Usage берётся из `stream_options.include_usage`,
  при отсутствии usage токены оцениваются по символам (флаг `estimated`);
  тарифы задаются переменными `*_PRICE_PER_1M`;
- **VictoriaMetrics single-node** (`deploy/ansible/templates/victoriametrics.*.j2`)
  слушает `127.0.0.1:8428`, скрейпит `note-ai /metrics` и `node_exporter`
  каждые 15 секунд, хранит данные 7 дней (`-retentionPeriod=7d`) и не
  принимает данные, если свободного места меньше 300 МБ;
- **node_exporter** слушает `127.0.0.1:9100` с системным коллектором;
- **Grafana 13.4** слушает `127.0.0.1:3000` и доступна по HTTPS на
  `https://<домен>/grafana/` (вход `admin` / пароль из секрета
  `GRAFANA_ADMIN_PASSWORD`), с провижинингом datasource `VictoriaMetrics` и
  дашбордом **Note AI / AI-агент** (25 панелей: доступность сервисов,
  состояние systemd-юнитов `note-ai`/`nginx`, маршруты HTTP, агент,
  инструменты, подтверждения, LLM, токены, расход, ретраи, ошибки, RAG,
  CPU/RAM/диск VPS, память процесса API). Аналитика и проверка обновлений
  Grafana отключены;
- **observer-агент** (`noteai-observer`, systemd `note-ai-observer.service`)
  ходит в внутренний API `/api/v1/monitor/*` (overview, requests, tools,
  metrics) с токеном `NOTEAI_OBSERVER_TOKEN`/`OBSERVER_TOKEN`, который
  генерируется на VPS один раз и хранится в `.env`/`/etc/note-ai-observer/`
  с правами 0600. Внутренний API отдаёт сводку по `model_calls`/`tool_calls`
  и проксирует PromQL в VictoriaMetrics; снаружи закрыт nginx (`404`).
  Observer работает через VK Messenger (сообщество + Long Poll, исходящий
  HTTPS к `api.vk.com`, без публичного вебхука) — секреты `VK_GROUP_TOKEN`,
  `VK_GROUP_ID`, `VK_ADMIN_USER_ID`; отвечает только администратору.
  Командами в чате можно менять расписание и бюджет: «присылай раз в 3 часа»,
  «каждые 30 минут», «отключи отчёты», «включи отчёты», «бюджет 2 доллара»,
  «покажи настройки», «пришли отчёт сейчас». Короткая форма «раз в 4ч» тоже
  понимается. Адаптивное расписание: «если данных нет присылай раз в 6ч а если
  есть нагрузка то раз в 2ч» — интервал 360/120 минут хранится в `observer.db`
  (`adaptive_enabled`, `idle_interval_minutes`, `busy_interval_minutes`):
  перед отчётом при запросах в окне алертов и после отчёта по числу запросов
  за период выбирается 2ч или 6ч; ручная команда интервала выключает
  адаптивность. Остальные вопросы уходят LLM-агенту с инструментами
  мониторинга; в промпт добавляются текущие настройки observer и оговорка, что
  собственные вызовы observer не попадают в `model_calls` note-ai. Настройки и
  состояние хранятся в
  `/var/lib/note-ai-observer/observer.db`. По умолчанию сводка раз в 3 часа,
  дневной бюджет `$1`; проверка ошибок (`>= 3` ошибок и доля `>= 20%` за 5 мин)
  и бюджета идёт каждые 60 секунд, алерты с cooldown 30 мин отправляются в VK.
  Алертинг через vmalert/Telegram не настраивался; сам observer тоже
  использует LLM для ответов и сводок.

  Observer следит и за самой доступностью API: каждые 60 секунд (и перед
  отчётом/ответом на вопрос) он напрямую проверяет health-check
  `OBSERVER_HEALTH_URL` (`http://127.0.0.1:8080/healthz`, не через внутренний
  monitor API, который живёт в том же процессе). При недоступности он
  отправляет в VK короткий алерт «Note AI недоступен» с URL проверки и
  командами диагностики, не дёргает LLM и инструменты и не шлёт длинные
  отчёты; при восстановлении приходит «Note AI снова доступен» с длительностью
  простоя. Состояние простоя хранится в `observer.db`, поэтому повторные
  тики не спамят, а перезапуск observer не теряет факт простоя.

  Отдельно observer проверяет **nginx** по `OBSERVER_NGINX_URL`
  (`https://<домен>/`, задаётся в `observer.env.j2`): если nginx упал или
  отдаёт не `200`, приходит алерт «Nginx недоступен или не отвечает» с
  командами `systemctl status nginx`, `nginx -t`, `journalctl -u nginx` и
  проверкой портов 80/443; при восстановлении — «Nginx снова доступен» с
  длительностью простоя (`nginx_down_since` в `observer.db`). При падении
  nginx или note-ai observer не вызывает LLM-агента и инструменты, а отдаёт
  короткую детерминированную сводку. На дашборде Grafana добавлена панель
  «Доступность сервисов systemd (note-ai, nginx)» по
  `node_systemd_unit_state{name=~"note-ai.service|nginx.service",state="active"}`.

  Инструмент агента `query_metrics` получает от API мониторинга не сырой
  многомесячный JSON VictoriaMetrics, а компактную сводку по каждой серии:
  `samples`, `min`, `max`, `min_at`, `max_at`, `first`, `last`, `changes`
  (и точки, если их не больше 120). Шаг по умолчанию —
  `30s`. В промпте агенту запрещено говорить «без просадок», если
  `min != max` или `changes > 0`: единичный `0` у
  `node_systemd_unit_state{...,state="active"}` или `up` за период обязан
  быть замечен и назван по времени.

Локальная проверка метрик:

```bash
curl -sS http://127.0.0.1:8095/metrics | grep '^noteai_'
```

CI (`.github/workflows/ci.yml`): Go тесты, типы воркспейсов, сборка веба
(artifact `note-ai-web`) и Metro-бандл мобильного приложения
(artifact `note-ai-mobile-bundle`). APK — отдельный workflow `mobile-release.yml`.

## День 34, часть 1 — экономия и кэширование

- **Эмбеддинги:** `embeddings.Client` кэширует вектор по ключу `модель + текст`
  (TTL 30 минут, до 2048 записей) и склеивает одинаковые строки внутри батча.
  Повторный RAG-поиск и переиндексация тех же чанков не тратят деньги.
- **Разбор планов:** `/api/v1/plans/parse` кэшируется по нормализованной фразе,
  часовому поясу и локальной дате (TTL 30 минут); фразы с относительными
  часами/минутами («через 2 часа») не кэшируются. Успешный LLM-ответ
  сохраняется, эвристический fallback — нет.
- **Повторные простые вопросы:** свежий диалог (`без conversation_id`) с
  коротким вопросом без глаголов изменения кэшируется по `user_id + вопрос +
  версия данных (count/sum updated_at заметок и планов) + локальная дата`.
  Изменение заметок/планов инвалидирует ответ; на повторном запросе SSE
  приходит из кэша (`"cached": true`, `delta` + `done`) без вызова модели.
  Кэш одного инстанса в памяти; одновременные одинаковые запросы singleflight
  не объединяются и могут оба уйти в модель.
- **Дешёвая модель:** `LLM_CHEAP_MODEL` (`opencode-go/hy4-flash`,
  $0,07/$0,281 за 1M) обрабатывает разбор планов и простые вопросы (≤180
  символов без слов изменения); сложные и изменяющие запросы идут на
  основную `opencode-go/deepseek-v4.1-flash` ($0,12/$0,48 за 1M). Цены
  задаются отдельно для каждой модели и попадают в `model_calls.cost_usd`.
- **Промпт:** системный промпт агента и описания инструментов сокращены без
  изменения семантики (убраны повторы и длинные формулировки); на каждом
  шаге агента экономится около половины prompt-токенов.
- **Метрики:** `noteai_cache_events_total{kind,result}` (`kind` = `embedding`,
  `plan_parse`, `ask`; `result` = `hit|miss`) в `/metrics`.
- **Без reasoning на простых сценариях:** для дешёвой модели передаётся
  `reasoning_effort: none` (`LLM_CHEAP_REASONING_EFFORT`): Hy4 Flash перестаёт
  тратить output-токены на рассуждения, ответы становятся быстрее и дешевле.
- **Замеры (одинаковый сценарий, реальный шлюз, до/после):** 12 → 8
  обращений к моделям, prompt-токены 20 486 → 12 663 (−38,2%), completion
  1 669 → 520 (−68,8%), стоимость `$0,00325944` → `$0,0013791` (−57,7%),
  время сценария 32,3 → 16,9 с. Под нагрузкой 30 параллельных запросов:
  30/30 успешно, 0 ошибок, p95 4,19 с, RSS ~100 МБ. Подробности —
  в [`results/day34/report.md`](results/day34/report.md).

## День 34, часть 2 — лимиты, очередь и отказоустойчивость

- **Лимиты на пользователя** (`internal/limits`): in-memory фиксированные окна
  `NOTEAI_RATE_PER_MINUTE` (20) и `NOTEAI_RATE_PER_DAY` (500, считается по
  локальной дате из `NOTEAI_DEFAULT_TZ`). Превышение — HTTP `429`,
  `Retry-After`, JSON `{"error":"user_rate_limit","message":"Слишком много
  запросов… Повторите через N сек."}` (или `user_daily_limit`).
- **Дневной бюджет сервиса**: `NOTEAI_DAILY_BUDGET_USD` (1.0) сверяется с
  суммой `model_calls.cost_usd` с локальной полуночи. При исчерпании новые
  запросы к модели получают HTTP `402` c `daily_budget_exceeded` и понятным
  текстом; кэшированные ответы продолжают отдаваться. Сброс — в полночь.
- **Очередь к модели**: `NOTEAI_QUEUE_CONCURRENCY` (4), `NOTEAI_QUEUE_MAX_WAITING`
  (20), `NOTEAI_QUEUE_WAIT_TIMEOUT` (15s). Ожидание ограничено; при переполнении
  HTTP `503` `queue_full` («Сервис сейчас перегружен…»), при таймауте `504`
  `queue_timeout` с `Retry-After`. Кэш-хиты и разбор планов без модели очередь
  не занимают (разбор планов занимает только на промахе кэша).
- **Отказ модели и таймаут**: `LLM_ATTEMPT_TIMEOUT` (30s) ограничивает одну
  попытку (включая зависший поток), `LLM_MAX_ATTEMPTS` (3) — число попыток.
  Повторяются только ошибки до первого токена: 429, 5xx, сеть, таймаут
  попытки; ошибка после начала потока не дублирует текст. Пользователь
  получает внятное сообщение: SSE `error` `{code:"model_error", message:"Модель
  сейчас недоступна (HTTP 503)… / Модель не ответила вовремя…"}`
  (маппинг `llm.UserMessage`); для `/plans/parse` работает детерминированный
  эвристический fallback.
- **Клиент**: `packages/client-ts` разбирает JSON-ошибки (`message`/`error`)
  вместо показа сырого JSON; веб и мобильное приложение показывают сообщение
  в баннере, SSE-ошибка отображается в `askError`.
- **Метрики**: `noteai_limit_rejections_total{reason}`,
  `noteai_queue_events_total{result}`, `noteai_queue_wait_seconds`,
  ошибки/ретраи LLM уже есть в `noteai_llm_*`.
- **Проверки под нагрузкой** (реальный шлюз): 30 параллельных запросов —
  30/30 OK, 0 ошибок, p95 20.12 с (при concurrency 8), RSS ~101 МБ; лимит 3/мин
  — 3 успешных, затем `429` с `Retry-After: 20`; бюджет `$0.00005` — второй
  запрос `402`, кэшированный ответ `200 cached:true`; отказ модели — SSE
  `model_error` с понятным текстом; очередь при concurrency 1 — `504
  queue_timeout` с `Retry-After`. Сравнение с Днём 33/34 — в
  [`results/day34/report-limits.md`](results/day34/report-limits.md).

## Голосовой ассистент (День 35)

В мобильном приложении вкладка «ИИ» умеет слушать вопрос и озвучивать ответ:

- **Голосовой ввод:** кнопка 🎙 рядом с полем вопроса запускает
  `expo-speech-recognition` (`ru-RU`, промежуточный текст сразу появляется в
  поле). Права микрофона запрашиваются при первом нажатии; при недоступности
  распознавания показывается понятная подсказка про микрофон клавиатуры.
- **Голосовой ответ:** после SSE-события `done` финальный текст ответа
  (включая ответы про планы, например «Какие у меня планы на неделе?»)
  очищается от Markdown и произносится через `expo-speech` на русском.
- **Настройки:** переключатель «Озвучка: вкл/выкл» и выбор голоса.
  Кнопка «Голос» циклически переключает «Системный», **каждый реально
  установленный русский голос TTS** и пресеты «Мужской / Женский»; под
  настройками показывается список «Голоса TTS: …», который вернул
  `Speech.getAvailableVoicesAsync()`. ID и порядок голосов различаются на
  разных телефонах, поэтому приложение не привязывается к конкретным ID или
  позициям: пол в подписи берётся только из метаданных, иначе голос можно
  выбрать напрямую из списка и проверить на слух. Тон (`pitch`) и скорость
  (`rate`) не подменяются — используются штатные параметры TTS
  (`pitch=1.0`, `rate=1.0`). Выбор сохраняется в `expo-secure-store`; если
  сохранённого голоса нет на другом устройстве, используется пресет/первый
  русский голос. При переключении голоса приложение сразу произносит
  короткую проверочную фразу; кнопка «🔊 Проверить» повторяет её. На
  устройстве с пятью системными русскими голосами женские — №1, №2 и №4,
  мужские — №3 и №5; приложение нумерует голоса и использует это
  соответствие для пресетов. Если отдельного женского голоса в системе нет,
  перед выбором нужно установить его в настройках Android TTS (Google
  Речевые услуги → Голосовые данные).
  Ответ можно остановить кнопкой «Остановить голос» или кнопкой «Стоп» во
  время генерации.
- **Без изменений бэкенда:** используются существующие SSE-поток и общий
  `client-ts`; вопрос можно задать голосом, с клавиатуры или дополнить
  надиктованное вручную.

## Ограничения

- Ассистент работает только с заметками и планами пользователя (через
  инструменты и RAG-фрагменты), в интернет за фактами не ходит. Если данных
  в заметках не хватает, он сообщает об этом и задаёт уточняющий вопрос.
- При недоступности сервиса эмбеддингов RAG-поиск возвращает ошибку
  инструмента; заметка при этом сохраняется и будет проиндексирована позже.
- Голосовой ввод планов в мобильном приложении использует системный
  распознаватель речи (на Android — сервис Google): без него остаётся
  микрофон клавиатуры. На вебе голосового ввода нет.
- Вход по логину и паролю, без восстановления пароля и смены пароля из
  интерфейса; один активный токен на пользователя (вход на новом устройстве
  разлогинивает старое).
- Событие в календаре создаётся один раз по кнопке; изменения и удаление
  плана не синхронизируются с календарём.
- iOS-сборка не делалась: проверялось на Android (APK) и в вебе.
- В истории заметок нет версионирования и совместного доступа — у каждого
  пользователя свои заметки и планы.
- SQLite и один процесс API: для личного сервиса этого достаточно.
- Мониторинг и observer работают на том же VPS 1 vCPU / 1 ГБ RAM
  (VictoriaMetrics, Grafana, node_exporter, note-ai-observer в systemd с
  MemoryMax); retention метрик — 7 дней. Grafana хранит свой SQLite в
  `/var/lib/grafana`, observer — в `/var/lib/note-ai-observer/observer.db`.
  Доставка сводок/алертов требует заполнить VK-секреты; без них observer
  работает в log-only режиме. Стоимость — оценка по настроенным тарифам,
  а не биллинг провайдера; observer-запросы к LLM в общие метрики
  `model_calls` не пишутся.

## Результаты Дня 31

- Отчёт: [`results/day31/report.md`](results/day31/report.md)
- Видео: [папка `task7-31` на Google Drive](https://drive.google.com/drive/folders/1gKgUzLZA5PzyqqeLTA8Jl_W2NMnE_s6H?usp=sharing)
- APK: [GitHub Release `mobile-v0.1.1`](https://github.com/DarkonGH/aiChallenge10-note-ai/releases/tag/mobile-v0.1.1)

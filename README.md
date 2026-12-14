# Note AI — заметки с ассистентом

Свой сервис с нуля для Дня 31: личные заметки и ИИ-ассистент, который отвечает
на вопросы **по вашим заметкам** и присылает ответ потоком.

Сервис состоит из трёх слоёв в одной монорепе:

| Слой | Где | Стек |
|---|---|---|
| Бэкенд + API | `services/api` | Go 1.25, chi, SQLite (modernc, без CGO), SSE |
| Веб | `apps/web` | React 19, Vite 7, TypeScript |
| Мобильное приложение | `apps/mobile` | Expo SDK 58 / React Native 0.88, Android APK |
| Общий клиент API | `packages/client-ts` | TypeScript-клиент + парсер SSE |
| Общий контракт | `packages/contracts` | OpenAPI 3.1 (`openapi.yaml`) |
| Инфраструктура | `deploy`, `.github/workflows` | Caddy, systemd, GitHub Actions → VPS |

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
мобильное приложение: CRUD заметок, health и стриминговый `ask()`.

## Сквозная работа с ИИ

1. Пользователь задаёт вопрос в веб-интерфейсе или в мобильном приложении.
2. Клиент отправляет `POST /api/v1/ask` и читает ответ как SSE-поток.
3. Go-сервер ранжирует заметки по релевантности (`internal/search`), собирает
   из них контекст (до 5 заметок / 6000 символов) и стримит ответ модели
   через OpenAI-совместимый `/chat/completions`.
4. События уходят обратно в том же порядке: `context` → много `delta` → `done`
   (или `error`). Веб и мобильное приложение показывают текст по мере генерации,
   а кнопка «Стоп» обрывает запрос через `AbortController`.

API-ключ модели хранится только на сервере (`.env`), в веб- и мобильный клиент
он не попадает.

## Быстрый старт (локально)

Нужны Go 1.25+, Node 22+, Ollama с моделью `qwen2.5:7b` (или облачный ключ).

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
| `NOTEAI_API_TOKEN` | пусто | токен `Authorization: Bearer`, пусто — без проверки |
| `LLM_BASE_URL` | `http://127.0.0.1:11434/v1` | OpenAI-совместимый endpoint |
| `LLM_MODEL` | `qwen2.5:7b` | модель |
| `OPENAI_API_KEY` | — | ключ провайдера (только на сервере) |
| `LLM_EXTRA_HEADERS` | — | доп. заголовки шлюза: `Name: value; ...` |
| `NOTEAI_CONTEXT_NOTES` / `NOTEAI_CONTEXT_CHARS` | `5` / `6000` | размер контекста |
| `NOTEAI_REQUEST_TIMEOUT` | `120s` | таймаут запроса к модели |

Локально используется Ollama (`qwen2.5:7b`), в продакшене — DeepSeek через
`https://opencode.ai/inference/openai/v1` с обязательным заголовком
`x-opencode-session` (задаётся в `LLM_EXTRA_HEADERS`).

## API

Контракт: [`packages/contracts/openapi.yaml`](packages/contracts/openapi.yaml).

| Метод | Путь | Что делает |
|---|---|---|
| `GET` | `/healthz` | статус, модель, время |
| `GET` | `/api/v1/notes?q=&limit=` | список/поиск заметок |
| `POST` | `/api/v1/notes` | создать заметку |
| `GET`/`PATCH`/`DELETE` | `/api/v1/notes/{id}` | чтение/правка/удаление |
| `POST` | `/api/v1/ask` | вопрос по заметкам, ответ — SSE |

Пример стрима:

```bash
curl -N -X POST http://127.0.0.1:8095/api/v1/ask \
  -H 'content-type: application/json' \
  -d '{"question":"Сколько стоил коврик для йоги?"}'

event: context
data: {"model":"qwen2.5:7b","note_ids":[1],"notes":1}

event: delta
data: {"text":"3500"}

event: done
data: {"elapsed_ms":3400,"chars":42,"notes":1}
```

## Тесты

```bash
# Go: store, search, LLM-клиент, HTTP API (включая SSE и авторизацию)
npm run test:api

# TypeScript: типы всех воркспейсов
npm run typecheck

# Сборка веба
npm run build:web

# Проверка бандла мобильного приложения (Metro, без устройства)
cd apps/mobile && npx expo export --platform android --output-dir /tmp/noteai-expo
```

## Мобильное приложение (APK)

Expo Go не используется — собирается нативный APK через EAS Build:

```bash
npm install -g eas-cli
cd apps/mobile
eas login
eas init                       # привязывает проект к аккаунту expo.dev
EXPO_PUBLIC_API_URL=https://<домен> \
EXPO_PUBLIC_API_TOKEN=<токен> \
  eas build -p android --profile preview
```

`eas.json` с профилем `preview` лежит в `apps/mobile`. Готовый APK
устанавливается на Android-устройство (Redmi Note 8 Pro).

## Деплой на VPS

VPS: `rypqaqzj.serv-dns.ru`, 1 vCPU / 1 GB RAM, Ubuntu. Ollama туда не влезает,
поэтому в продакшене используется облачная модель.

```
/opt/note-ai/
├── note-ai          # бинарь linux/amd64
├── web/             # собранный React
├── data/notes.db    # SQLite
└── .env             # ключи и настройки (chmod 600)
```

Один раз на сервере (под root):

```bash
scp -r deploy root@<VPS>:/root/note-ai-deploy
ssh root@<VPS> 'bash /root/note-ai-deploy/bootstrap.sh'
# заполнить /opt/note-ai/.env (NOTEAI_API_TOKEN, OPENAI_API_KEY, ...)
# подключить /etc/caddy/note-ai.caddy в /etc/caddy/Caddyfile и перезапустить caddy
```

Скрипт создаёт пользователя `noteai`, каталоги, systemd-юнит
`deploy/note-ai.service` и заготовку `.env`.

Дальше — автоматический деплой через GitHub Actions
(`.github/workflows/deploy.yml`): на каждый push в `main` workflow

1. запускает `go test ./...`;
2. собирает веб (`npm run build:web`);
3. собирает статический бинарь `linux/amd64` (`CGO_ENABLED=0`);
4. упаковывает `note-ai` + `web/` в `note-ai-release.tgz`;
5. по SSH загружает архив на VPS, распаковывает в `/opt/note-ai`,
   перезапускает `systemctl restart note-ai` и ждёт `GET /healthz`.

Секреты репозитория (Settings → Secrets and variables → Actions):

| Секрет | Значение |
|---|---|
| `VPS_HOST` | IP или домен VPS |
| `VPS_USER` | пользователь с SSH-доступом и `sudo` без пароля (например `root`) |
| `VPS_SSH_KEY` | приватный ed25519-ключ для входа на VPS |

Ключ облачной модели и токен API живут только в `/opt/note-ai/.env` на VPS.

Caddy (`deploy/Caddyfile`) отдаёт статику веба и проксирует `/api/*` и
`/healthz` на `127.0.0.1:8080` с `flush_interval -1`, чтобы SSE не буферизовался.

CI (`.github/workflows/ci.yml`) дополнительно проверяет типы воркспейсов и
сборку Metro-бандла мобильного приложения.

## Ограничения

- Ассистент отвечает только по сохранённым заметкам; в интернет не ходит.
- Токен API в мобильном приложении зашивается при сборке через
  `EXPO_PUBLIC_API_TOKEN` — для личного сервиса этого достаточно, но он
  извлекается из APK. Полноценный вход по пользователям не делался.
- iOS-сборка не делалась: проверялось на Android (APK) и в вебе.
- В истории заметок нет версионирования и совместного доступа.
- SQLite и один процесс API: для личного сервиса этого достаточно.

## Результаты Дня 31

- Отчёт: [`results/day31/report.md`](results/day31/report.md)
- Видео и APK: папка `task6-31` на Google Drive

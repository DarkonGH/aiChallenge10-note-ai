# День 31. Note AI — свой сервис с нуля

**Задание:** придумать сервис и сделать его монорепой: фронтенд + бэкенд + мобильное приложение, общий код между слоями, сквозная работа с ИИ (запрос проходит через все три слоя) и автоматическое развёртывание на VPS. Формат сдачи — видео + код.

**Сервис:** **Note AI** — личные заметки с ИИ-ассистентом. Пользователь пишет заметки, задаёт вопросы по ним и по своим планам, получает потоковый ответ. Фразы вроде «записался к стоматологу в среду в 14:00» ИИ разбирает в план с датой и временем; план можно добавить в календарь телефона или скачать как `.ics`.

- Репозиторий: <https://github.com/DarkonGH/aiChallenge10-note-ai>
- Прод: <https://87-247-142-229.sslip.io>
- APK v0.1.1: [GitHub Release `mobile-v0.1.1`](https://github.com/DarkonGH/aiChallenge10-note-ai/releases/tag/mobile-v0.1.1)
- Видео: [папка `task7-31` на Google Drive](https://drive.google.com/drive/folders/1gKgUzLZA5PzyqqeLTA8Jl_W2NMnE_s6H?usp=sharing) — `day31-note-ai.mp4` (файл не хранится в git; локально `results/day31/day31-note-ai.mp4`: 110,5 с, 1352×970, 8 fps, h264, 1,0 МБ)

---

## 1. Монорепа и три слоя

```text
note-ai/
├── apps/
│   ├── web/                 React 19 + Vite 7, TypeScript
│   └── mobile/              Expo SDK 58 + React Native 0.88, Android APK
├── packages/
│   ├── client-ts/           общий TypeScript-клиент API и SSE
│   └── contracts/           OpenAPI 3.1 — контракт API
├── services/
│   └── api/                 Go 1.26, chi, SQLite, SSE
├── deploy/
│   ├── build-release.sh     сборка linux/amd64 бинарника и web
│   └── ansible/             playbook, шаблоны nginx/systemd/.env
└── .github/workflows/       ci, build-release, deploy, provision, mobile-release
```

| Слой | Технологии | Что делает |
|---|---|---|
| Бэкенд | Go 1.26, chi, SQLite, SSE | пользователи, заметки, планы, ИИ-ответы и разбор фраз |
| Веб | React 19, Vite 7, TypeScript | заметки, планы, ИИ-чат, `.ics` в календарь |
| Мобильное | Expo SDK 58, React Native 0.88 | те же экраны на Android, системный календарь |
| Общий код | `@noteai/client-ts`, `openapi.yaml` | типы, контракт, вызовы API и потоковый SSE для веба и мобильного |

## 2. Общий код между слоями

`packages/client-ts` используется и вебом, и мобильным приложением:

- типы `Note`, `Plan`, `User`, `AskEvent` (`context` → `delta`* → `done` / `error`);
- `SseParser` — разбор Server-Sent Events;
- `NoteAiClient`: `register` / `login` / `me`, CRUD заметок и планов, `parsePlan`, `ask` с потоковой выдачей и отменой через `AbortController`;
- мобильное приложение передаёт свой `fetch` из `expo/fetch`, веб использует браузерный — код клиента один.

Контракт API лежит в `packages/contracts/openapi.yaml` (OpenAPI 3.1): авторизация, заметки, планы, `/plans/parse`, `/ask` (SSE).

## 3. Сквозной ИИ через все три слоя

```text
Web (React) / Mobile (Expo)
        │  NoteAiClient.ask() → POST /api/v1/ask, SSE
        ▼
Go API (services/api)
        │  ранжирование заметок + ближайшие планы на 7 дней
        │  OpenAI-совместимый клиент, ключ только на сервере
        ▼
Cloud LLM: opencode-go/deepseek-v4.1-flash
```

- **Ответы на вопросы.** `/api/v1/ask` собирает контекст (релевантные заметки и планы на 7 дней), стримит ответ событиями SSE: `context`, `delta`, `done`.
- **Разбор фраз в планы.** `/api/v1/plans/parse` просит модель вернуть строгий JSON `{title, due_at}`. Если модель ответила невалидно или недоступна — включается детерминированный эвристический парсер на Go (даты, дни недели, время, «через N дней»).
- **Без ключа в клиенте.** `OPENAI_API_KEY` хранится только в `.env` на VPS; веб и мобильное приложение его не знают.
- Локальная Ollama `qwen2.5:7b` использовалась на этапе разработки; на VPS (1 vCPU, 1 ГБ RAM) работает облачная модель через OpenAI-совместимый шлюз.

## 4. Пользователи, заметки, планы, календарь

- Вход по **логину и паролю** (без почты и Telegram): пароль — argon2id, токен — случайные 32 байта, в базе только SHA-256 хеш токена.
- Режимы регистрации: `open` / `code` / `closed`. На проде включён `code` — нужен код приглашения. Первый зарегистрированный пользователь забирает старые заметки без владельца.
- Данные изолированы по `user_id`: чужую заметку или план получить нельзя (404).
- **Планы:** фраза → ИИ-разбор → карточка с редактируемым названием и временем → сохранение; список группируется по дням (Сегодня / Завтра / дата), есть отметка «выполнено» и удаление.
- **Календарь:** в вебе — скачивание `.ics` (VEVENT + напоминание за час); в мобильном — добавление события в системный календарь через `expo-calendar`.
- `/api/v1/ask` учитывает и заметки, и планы: на вопрос «Что у меня на этой неделе?» ответ строится по ближайшим планам.

## 5. Автоматическое развёртывание на VPS

**Сервер:** Ubuntu 26.04, 1 vCPU, 1 ГБ RAM, 15 ГБ диска. nginx + Let's Encrypt, systemd-юнит `note-ai` (запуск от пользователя `noteai`, `ProtectSystem=strict`, `MemoryMax=512M`), порт приложения `127.0.0.1:8080` снаружи закрыт.

**Ansible только из GitHub Actions** — локальных скриптов провижининга нет:

- `deploy/ansible/playbook.yml`, теги `provision` и `release`;
- `templates/`: `note-ai.env.j2` (0600, `no_log`), `note-ai.service.j2`, `nginx.conf.j2`, `nginx-limits.conf.j2`;
- `provision` — пакеты, пользователь, каталоги, `.env`, systemd, nginx с двумя фазами: HTTP + ACME → `certbot certonly --webroot` → HTTPS-конфиг; повторный запуск идемпотентен и сертификат не перевыпускает;
- `release` — распаковка релизного архива в `/opt/note-ai`, права, `systemctl restart note-ai`, ожидание `/healthz` и публичной главной;

**Workflows:**

| Workflow | Запуск | Что делает |
|---|---|---|
| `ci.yml` | push, PR | `go vet` + `go test`, typecheck и сборка веба, Android-бандл Expo |
| `build-release.yml` | `workflow_call` | тесты, сборка `note-ai` (linux/amd64, CGO off) и web → артефакт `note-ai-release.tgz` |
| `deploy.yml` | push в `main` | build-release → Ansible `--tags release` по SSH |
| `provision.yml` | `workflow_dispatch` | build-release → Ansible `--tags provision,release` на чистый сервер |
| `mobile-release.yml` | push в `main`, тег `mobile-v*` | EAS Build (`--local`) собирает APK, на теге создаёт GitHub Release с `note-ai-v<версия>.apk` и `SHA256SUMS` |

Секреты в GitHub: `VPS_HOST`, `VPS_USER`, `VPS_SSH_KEY`, `OPENAI_API_KEY`, `NOTEAI_REGISTRATION_CODE`, `NOTEAI_DOMAIN`, `EXPO_TOKEN`. Переменные: `LLM_BASE_URL`, `LLM_MODEL`, `LLM_EXTRA_HEADERS`.

**APK:** `mobile-v0.1.1` → `note-ai-v0.1.1.apk`, 67 039 823 байта, SHA-256 `fd77fc432f044ad60cb6eac6fd9ecf0f20b3468d35d9ab7b18c33614c6bce3bc`. Установлен на Redmi Note 8 Pro.

## 6. Проверка требований

### 👉 Один и тот же запрос отрабатывает из веба и из мобильного приложения

Веб, прод-пользователь `demo31`, запрос **«Что у меня на этой неделе?»** (лог [`prod-ask.log`](prod-ask.log)):

- `POST /api/v1/ask` → HTTP 200, `text/event-stream`,
- `context`: модель `opencode-go/deepseek-v4.1-flash`, 2 плана в контексте,
- 16 событий `delta`, `done`: **153 символа за 2028 мс**,
- ответ перечисляет оба плана: «Позвонить маме» (16 декабря 09:30) и «Приём у стоматолога» (16 декабря 14:00).

Скриншоты прода (аккаунт `demo31`): [`web-notes.jpg`](web-notes.jpg), [`web-plans.jpg`](web-plans.jpg), [`web-ask.jpg`](web-ask.jpg).

**Тот же запрос с телефона и с десктопа (один аккаунт `@denis`, одни и те же данные):**

| Где | Файл | Что видно |
|---|---|---|
| Redmi Note 8 Pro, APK v0.1.1 | [`mobile-notes.jpg`](mobile-notes.jpg) | вкладка «Заметки» под `@denis`: заметки «Мотособака» и «Кофемашина» |
| Redmi Note 8 Pro, APK v0.1.1 | [`mobile-ask.jpg`](mobile-ask.jpg) | вкладка «ИИ», запрос **«какие планы на неделю»**, контекст «1 заметок и 0 планов · opencode-go/deepseek-v4.1-flash», ответ: «В планах на ближайшие 7 дней записей нет. Есть только заметка от 2026-12-15: сдать кофемашину в ремонт — но она не отмечена как план на неделю.» |
| Веб (десктоп) | [`desktop-ask.png`](desktop-ask.png) | тот же аккаунт `@denis`, тот же запрос «какие планы на неделю» → **тот же ответ дословно** и тот же контекст «1 заметок и 0 планов» |

Веб и мобильное приложение используют один и тот же `NoteAiClient` и один и тот же `POST /api/v1/ask` — на одном аккаунте и одних данных они возвращают одинаковый ответ.

### 👉 После пуша изменения доезжают до VPS без ручных действий

Мерж PR #3 (`5383834`) → workflow `deploy` ([run 49643926237](https://github.com/DarkonGH/aiChallenge10-note-ai/actions/runs/49643926237)) завершился успешно: `build-release` собрал архив, Ansible с тегом `release` обновил `/opt/note-ai`, перезапустил сервис и дождался healthcheck. Ручных действий на сервере не было.

Лог: [`deploy-and-reboot.log`](deploy-and-reboot.log).

### 👉 После перезапуска сервера всё поднимается само

`ssh noteai-vps reboot` → SSH вернулся примерно через 35 секунд:

- `note-ai` и `nginx` — `active` и `enabled`;
- слушают `0.0.0.0:80/443` (nginx) и `127.0.0.1:8080` (note-ai);
- `https://87-247-142-229.sslip.io/` → HTTP 200, JS-ассет 200, `/healthz` → HTTP 200 `{"model":"opencode-go/deepseek-v4.1-flash","status":"ok"}`;
- порт 8080 снаружи недоступен.

## 7. Проверки в коде

```bash
cd services/api && go vet ./... && go test ./...   # все пакеты ok
npm run typecheck --workspaces                      # web, mobile, client-ts — чисто
npm run build:web                                   # vite build OK
```

Go-тесты (`auth`, `httpapi`, `llm`, `planner`, `search`, `store`) покрывают: регистрацию и режимы регистрации, логин и ротацию токена, изоляцию заметок и планов между пользователями, CRUD, разбор фраз через LLM и эвристический fallback, `/ask` с планами в контексте, SSE-поток и ошибки апстрима.

В репозитории 87 отслеживаемых файлов (после добавления новых скриншотов), около 19 000 строк; видео `day31-note-ai.mp4` в git не входит (исключено `.gitignore`, загружается в Google Drive — папка [`task7-31`](https://drive.google.com/drive/folders/1gKgUzLZA5PzyqqeLTA8Jl_W2NMnE_s6H?usp=sharing)).

## 8. Видео

`day31-note-ai.mp4` (110,5 с, 1352×970, 8 fps, h264, 1,0 МБ) лежит в [папке `task7-31` на Google Drive](https://drive.google.com/drive/folders/1gKgUzLZA5PzyqqeLTA8Jl_W2NMnE_s6H?usp=sharing); APK — в GitHub Releases. Локальная копия — в `results/day31/`, в репозиторий не коммитится (`.gitignore`: `results/day31/*.mp4`). Содержание: архитектура монорепы, общий клиент, реальные скриншоты прод-веба (заметки, планы, ИИ-ответ), скриншоты с телефона Redmi Note 8 Pro (заметки и ИИ-ответ в APK v0.1.1) и веб-десктопа с тем же вопросом «какие планы на неделю» и тем же ответом, лог потокового `/ask`, GitHub Actions `ci` / `deploy` / `mobile-release`, перезапуск сервера, APK в GitHub Releases, ограничения.

## 9. Ограничения

- ИИ отвечает только по заметкам и планам пользователя; внешних знаний у ассистента нет.
- Нет восстановления и смены пароля; у пользователя один активный токен (новый вход завершает старую сессию).
- Событие в календарь создаётся один раз, синхронизации с календарём нет.
- iOS-сборка не делалась — только Android APK.
- SQLite в одном процессе; для нескольких инстансов нужна внешняя БД.
- Ссылка на прод-API зашита в `apps/mobile/eas.json` при сборке (`EXPO_PUBLIC_API_URL`), потому что EAS не читает переменные GitHub.
- На проде включён режим регистрации по коду приглашения.
- В ответе модели может отображаться markdown-разметка (`**`) как обычный текст.
- В вопросе «Что у меня на этой неделе?» релевантные заметки не попали в контекст (0 заметок, 2 плана): ранжирование по словам не нашло совпадений с заметками, ответ строился по планам.
- На Android системная панель навигации может перекрывать нижний край поля ввода в мобильном приложении (нужен safe-area отступ).

## 10. Файлы результата

```text
results/day31/
├── report.md
├── day31-note-ai.mp4
├── prod-ask.log
├── deploy-and-reboot.log
├── web-notes.jpg
├── web-plans.jpg
├── web-ask.jpg
├── mobile-notes.jpg
├── mobile-ask.jpg
└── desktop-ask.png
```

`day31-note-ai.mp4` лежит в `results/day31/` локально, но не в git — видео загружено в Google Drive: [папка `task7-31`](https://drive.google.com/drive/folders/1gKgUzLZA5PzyqqeLTA8Jl_W2NMnE_s6H?usp=sharing).

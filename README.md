# ProtoVibe

![ProtoVibe — пин-комментарии и карта веток](/docs/media/readme-hero.svg)

**Опубликуйте кликабельный прототип, соберите комментарии прямо на экране и покажите правку в отдельной ветке.** ProtoVibe хранит версии, обсуждения и превью в одном проекте. Сервис можно запустить на своём сервере одним Go-бинарником со встроенным SQLite.

[Демо](#демо) · [Запуск локально](#быстрый-старт) · [Раскатка на VPS](#раскатка-на-vps) · [API](./docs/PROTOCOL.md)

## Демо

**51 секунда.** Два участника обсуждают изменения в прототипе Kora One. В карте видно, откуда взялись ветки Chalk и Graphite. Затем в ролике можно сравнить результат с исходником и открыть его на телефоне по QR.

https://github.com/user-attachments/assets/269717fd-c522-4b0c-a0e1-f5bb2a037bf4

<details>
<summary>Музыка в ролике</summary>

Барабаны — Spencer Tweedy, [Drumprints](https://spencertweedy.com/drumprints), записи «DP2301 Longform 101» и «DP2301 Contact Sheet 101 A». Бас — YellowTree, [Bass Groove #69 [raw]](https://freesound.org/s/811772/). Записи опубликованы под [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/). Для ролика фрагменты смонтированы и сведены.

</details>

## Быстрый старт

### Локально, без Docker

Требуется Go 1.27+ (см. `go.mod`) и Python 3 для helper-скриптов.

```bash
# Собрать ./cmd/protovibe и запустить локально на loopback
make local
```

Скрипт сам сгенерирует изолированный токен в `data/local/secrets.json` (файл в `.gitignore`) и поднимет:
- **Админка и вьюер:** `http://127.0.0.1:8137`
- **Контент (отдельный origin):** `http://localhost:8137`

> Хосты `BASE_URL` и `CONTENT_URL` обязательно должны отличаться (`127.0.0.1` и `localhost` локально, два поддомена в продакшене): если они совпадут, все запросы уйдут в обработчик контента и админка вернёт `404`.

#### Прогон полного демо-цикла ревью

Во втором терминале:

```bash
make demo-seed   # публикует 2-экранный прототип и печатает version_url
make demo-read   # показывает версии и комментарии
```

Откройте `version_url` в браузере, оставьте пин-комментарий, затем выполните цикл «ветка → правка → закрытие комментария → проверка конфликта 409»:

```bash
python3 scripts/demo.py publish --from "$seed_version" --variant button
python3 scripts/demo.py publish --from "$button_version" --variant fix
python3 scripts/demo.py resolve --id "$comment_id" --version "$fix_version"
python3 scripts/demo.py conflict --from "$button_version" --variant fix
python3 scripts/demo.py read
```

## Возможности

- **Пин-комментарии поверх макета** — команда оставляет замечания прямо на конкретных элементах интерфейса, с тредами, ответами и статусами решения.
- **Версии и ветки (как в Git)** — параллельные дизайн-гипотезы (`main`, `feature`, ветки ревьюеров), защита от перезаписи устаревших версий (`HTTP 409`) и неизменяемые архивы версий.
- **Интерактивная карта версий и экранов** — граф веток и переходов на базе React Flow с превью каждой версии и переходом в один клик.
- **Просмотр на мобильных устройствах и QR** — переключение рамок `Desktop / iPhone / Android`, генерация QR-кода и PWA-манифест для теста на реальном телефоне.
- **Готов к AI-агентам** — встроенная генерация персонального промпта и временного токена для агента, а также готовые скилы раскатки и публикации в [`skills/`](./skills/).
- **Изоляция контента** — прототипы отдаются с отдельного домена (`CONTENT_URL`) в строгом CSP/sandbox.

## Раскатка на VPS

1. Подготовьте `.env` на сервере:

```bash
cp .env.example .env
chmod 600 .env
# Сгенерируйте INGEST_TOKEN: openssl rand -hex 32
# Заполните BASE_URL, CONTENT_URL и INGEST_TOKEN в .env
```

2. Поднимите контейнер:

```bash
docker compose up -d --build
curl -fsS http://127.0.0.1:8080/healthz
```

3. Настройте reverse proxy на `127.0.0.1:8080` для двух доменов и закройте админку (`/` и `/admin/*`):
   - **Caddy (авто-HTTPS):** готовый шаблон в [deploy/Caddyfile.example](./deploy/Caddyfile.example)
   - **Nginx:** готовый шаблон в [deploy/nginx.conf.example](./deploy/nginx.conf.example)

> **Важно про админку:** у `/` и `/admin/*` нет встроенной авторизации — закрывайте их на уровне reverse proxy (BasicAuth, Authelia, Authentik, VPN). Публичными должны оставаться `/p/`, `/static/`, `/healthz`, `/login`, `/logout`, `/my`, `/api/` (защищён `Bearer`-токеном) и весь `CONTENT_URL` (`/c/`).

## Скилы для AI-агентов

В папке [`skills/`](./skills/) лежат готовые `SKILL.md` без зашитых ключей — их можно подключить в Antigravity, Claude Code, Codex или OpenCode:

- **[`skills/protovibe-deploy/SKILL.md`](./skills/protovibe-deploy/SKILL.md)** — пошаговая раскатка на VPS (DNS двух доменов, Docker Compose, Caddy/Nginx, smoke-тесты, бэкапы SQLite и обновления).
- **[`skills/protovibe-publish/SKILL.md`](./skills/protovibe-publish/SKILL.md)** — рабочий флоу агента: скачать версию → поправить HTML → опубликовать ветку → разобрать `409` → прочитать и закрыть пин-комментарии.

## Переменные окружения

| Переменная | Обязательна | По умолчанию | Описание |
|---|---|---|---|
| `BASE_URL` | да | — | Публичный URL вьюера, админки и API (`https://proto.example.com`) |
| `CONTENT_URL` | да | — | Отдельный origin для HTML-контента прототипов (`https://proto-content.example.com`) |
| `INGEST_TOKEN` | да | — | Мастер-токен (`Authorization: Bearer ...`) для `/api/*` |
| `LISTEN` | нет | `:8080` | Адрес прослушивания HTTP-сервера |
| `DB_PATH` | нет | `/data/proto.db` | Путь к файлу SQLite |
| `DATA_DIR` | нет | `/data` | Каталог хранения распакованных версий |
| `MAX_BUNDLE_MB` | нет | `50` | Максимальный размер архива версии в МБ |
| `NTFY_URL` | нет | — | URL сервера `ntfy` для пуш-уведомлений |
| `NTFY_TOPIC` | нет | `proto` | Топик `ntfy` |
| `NTFY_TOKEN` | нет | — | Bearer-токен `ntfy` |
| `RYBBIT_URL` | нет | — | Опциональный бэкенд аналитики и session replay (Rybbit) |
| `RYBBIT_SITE_ID` | нет | — | ID сайта в Rybbit |
| `RYBBIT_API_KEY` | нет | — | API-ключ Rybbit |

## Публикация через API

```bash
COPYFILE_DISABLE=1 tar -czf bundle.tar.gz -C ./dist .
curl -fsS -X POST \
  -H "Authorization: Bearer $INGEST_TOKEN" \
  -F 'manifest={"slug":"demo-flow","project":"demo","title":"Демо-флоу","platform":"mobile","start":"home","note":"v1","screens":[{"id":"home","title":"Главная"}]}' \
  -F bundle=@bundle.tar.gz \
  "$BASE_URL/api/protos/demo-flow/versions"
```

Полная спецификация API, ветвления, прав ревьюеров и `postMessage`-протокола — в [docs/PROTOCOL.md](./docs/PROTOCOL.md).

## Разработка и проверка

```bash
make test   # запустить все Go-тесты без кэша
make build  # собрать бинарник в bin/protovibe
make map    # пересобрать бандл карты версий из web/map/ в internal/server/static/
```

### Безопасность

- В репозитории нет реальных ключей, токенов, баз данных и приватных доменов.
- `.env`, `.env.*` (кроме `.env.example`), `data/`, `*.db*`, `secrets.json`, `*.key`, `*.pem` и бинарники исключены в [`.gitignore`](./.gitignore).

## Структура проекта

```text
protovibe/
├── cmd/protovibe/             # Точка входа (main.go)
├── internal/server/           # Ядро Go-сервера, SQLite-хранилище, HTTP API и тесты
│   ├── static/                # Встраиваемая статика (вьюер, пин-слой, собранная карта)
│   └── templates/             # Встраиваемые HTML-шаблоны и шаблон промпта агента
├── web/map/                   # Исходники React Flow карты версий (esbuild -> internal/server/static)
├── deploy/                    # Шаблоны reverse proxy (Caddyfile.example, nginx.conf.example)
├── skills/                    # Скилы для AI-агентов
│   ├── protovibe-deploy/      # Скил раскатки на VPS / Docker / локально
│   └── protovibe-publish/     # Скил публикации версий, веток и работы с комментариями
├── docs/
│   └── PROTOCOL.md            # Полная спецификация HTTP API, веток, пинов и postMessage
├── examples/review-demo/      # Готовый 2-экранный прототип для проверки цикла ревью
├── scripts/                   # Локальный запуск (run-local.py) и демо-сценарий (demo.py)
├── Dockerfile                 # Multi-stage сборка в distroless (без CGO)
├── docker-compose.yml         # Запуск одной командой
├── Makefile                   # Команды для разработки, сборки, тестов и демо
└── .env.example               # Шаблон переменных окружения (без секретов)
```

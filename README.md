# ProtoVibe (`proto`)

Сервис хостинга кликабельных HTML-прототипов и видеороликов с версиями, ветками, интерактивной картой экранов/версий и пин-комментариями.

> **Безопасность и секреты:** в репозитории нет реальных ключей, токенов, баз данных и приватных доменов. Локальные секреты и данные (`.env`, `data/`, `*.db`, `secrets.json`) исключены через `.gitignore`. Для запуска используйте `.env.example` и сгенерируйте собственный `INGEST_TOKEN`.

## Архитектура

Один Go-бинарник со встроенными шаблонами, статикой и SQLite (`modernc.org/sqlite`, без CGO).

Для безопасности используются **два отдельных домена (origin)**, указывающих на один и тот же порт сервиса (`8080`):
- `BASE_URL` (например, `https://proto.example.com`) — вьюер (`/p/{token}`), админка (`/` и `/admin/*`), вход ревьюеров (`/login`, `/my`) и API (`/api/*`).
- `CONTENT_URL` (например, `https://proto-content.example.com`) — сами HTML/ресурсы прототипов (`/c/{token}/v{n}/...`), отдаются с жёстким CSP и `sandbox` (opaque origin).

> **Важно про админку:** у `/` и `/admin/*` нет встроенной авторизации — эти пути нужно закрыть на уровне reverse proxy (Nginx / Caddy / Traefik: BasicAuth, Authelia, Authentik, VPN и т.п.). Публичными должны оставаться `/p/`, `/static/`, `/healthz`, `/login`, `/logout`, `/my`, `/api/` (защищён `Bearer`-токеном) и весь `CONTENT_URL` (`/c/`).

## Быстрый старт (Docker Compose)

1. Скопируйте конфиг и задайте свои домены и токен:

```bash
cp .env.example .env
# сгенерируйте INGEST_TOKEN: openssl rand -hex 32
# заполните BASE_URL и CONTENT_URL в .env
```

2. Запустите контейнер:

```bash
docker compose up -d --build
```

3. Настройте reverse proxy (Caddy / Nginx / Traefik) на `127.0.0.1:8080`:
   - Направьте оба домена (`proto.example.com` и `proto-content.example.com`) на сервис, передавая заголовок `Host`.
   - Закройте `/` (exact) и `/admin/*` авторизацией на прокси.

### Пример для Caddy

```caddyfile
proto.example.com {
    @admin {
        path / /admin /admin/*
    }
    basic_auth @admin {
        # caddy hash-password --plaintext 'your-password'
        admin $2a$14$REPLACE_WITH_BCRYPT_HASH
    }
    reverse_proxy 127.0.0.1:8080
}

proto-content.example.com {
    reverse_proxy 127.0.0.1:8080
}
```

## Локальный запуск без Docker

Требуется Go 1.27+ (см. `go.mod`).

```bash
export LISTEN=127.0.0.1:8080
export BASE_URL=http://127.0.0.1:8080
export CONTENT_URL=http://localhost:8080
export INGEST_TOKEN=dev-token
export DB_PATH=./data/proto.db
export DATA_DIR=./data
mkdir -p ./data
go run .
```

Открывайте админку по `http://127.0.0.1:8080`. Контент использует
`http://localhost:8080` на том же сервере. Имена хостов должны отличаться:
при одинаковом хосте все запросы попадут в обработчик контента и админка вернёт 404.
Локальный сервер привязан к loopback, поскольку встроенной авторизации админки нет.

### Локальное демо ревью

Для изолированного демо запустите `python3 scripts/run-local.py`. Скрипт собирает
Proto и запускает его в текущем терминале. Админка доступна по
`http://127.0.0.1:8137`, контент загружается с `http://localhost:8137`.
База, сборка и закрытый токен хранятся в `data/local/`. Если порт занят,
задайте `--port` для запуска и соответствующий `--base` перед командой демо.

Во втором терминале выполните `python3 scripts/demo.py seed` и откройте
`version_url` из ответа. При повторном запуске `seed` покажет текущее состояние.
Оставьте комментарий во вьюере и выполните `python3 scripts/demo.py read`,
чтобы узнать его ID и номера версий. Подставляйте номера из ответов API.

```bash
python3 scripts/demo.py publish --from "$seed_version" --variant button
python3 scripts/demo.py publish --from "$button_version" --variant fix
python3 scripts/demo.py resolve --id "$comment_id" --version "$fix_version"
python3 scripts/demo.py conflict --from "$button_version" --variant fix
python3 scripts/demo.py read
```

Команды `publish` и `conflict` по умолчанию используют ветку `review`.
После публикации исправления команда `conflict` должна показать HTTP 409.

## Переменные окружения

| Переменная | Обязательна | По умолчанию | Описание |
|---|---|---|---|
| `BASE_URL` | да | — | Публичный URL вьюера и админки (`https://proto.example.com`) |
| `CONTENT_URL` | да | — | Публичный URL контента прототипов (`https://proto-content.example.com`) |
| `INGEST_TOKEN` | да | — | Мастер-токен (`Authorization: Bearer ...`) для API публикации и управления |
| `LISTEN` | нет | `:8080` | Адрес прослушивания HTTP-сервера |
| `DB_PATH` | нет | `/data/proto.db` | Путь к файлу SQLite |
| `DATA_DIR` | нет | `/data` | Каталог хранения распакованных версий прототипов |
| `MAX_BUNDLE_MB` | нет | `50` | Максимальный размер архива версии в МБ |
| `NTFY_URL` | нет | — | URL сервера ntfy для пушей о новых комментариях и версиях |
| `NTFY_TOPIC` | нет | `proto` | Топик ntfy |
| `NTFY_TOKEN` | нет | — | Bearer-токен ntfy |
| `RYBBIT_URL` | нет | — | URL бэкенда Rybbit (опциональная аналитика и session replay) |
| `RYBBIT_SITE_ID` | нет | — | ID сайта в Rybbit |
| `RYBBIT_API_KEY` | нет | — | API-ключ Rybbit |

## Публикация прототипа через API

```bash
tar -czf bundle.tar.gz -C ./dist .
curl -fsS -X POST \
  -H "Authorization: Bearer $INGEST_TOKEN" \
  -F 'manifest={"slug":"demo-flow","project":"demo","title":"Демо-флоу","platform":"mobile","start":"home","note":"v1","screens":[{"id":"home","title":"Главная"}]}' \
  -F bundle=@bundle.tar.gz \
  "$BASE_URL/api/protos/demo-flow/versions"
```

Полная спецификация протокола, веток, пинов и прав ревьюеров — в [PROTOCOL.md](./PROTOCOL.md).

## Проверка и сборка

```bash
go test ./...
```

Исходники интерактивной карты экранов лежат в `_map/` (собранный бандл уже закоммичен в `static/map.js` и `static/map.css`, пересборка нужна только при правке `_map/src/`).

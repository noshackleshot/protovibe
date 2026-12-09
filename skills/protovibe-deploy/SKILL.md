---
name: protovibe-deploy
description: Раскатка и эксплуатация self-hosted сервиса ProtoVibe (локально, через Docker Compose на VPS с двумя доменами, TLS, защитой админки через Caddy/Nginx, бэкапами SQLite и проверкой работоспособности). Используй, когда просят «раскатить ProtoVibe», «поднять сервис прототипов на сервере», «настроить домены и reverse proxy для ProtoVibe» или «проверить прод-деплой ProtoVibe».
---

# ProtoVibe — Скил раскатки (Deploy & Operations)

## Архитектурные инварианты (проверяй до старта)

1. **Два отдельных origin (домена или хоста):**
   - `BASE_URL` (например, `https://proto.example.com`) — вьюер `/p/{token}`, админка `/` и `/admin/*`, вход ревьюеров `/login`, `/my`, API `/api/*`.
   - `CONTENT_URL` (например, `https://proto-content.example.com`) — сами HTML-файлы и ассеты прототипов (`/c/{token}/v{n}/...`) в строгом CSP/sandbox.
   - Оба хоста проксируются на **один и тот же порт** (`127.0.0.1:8080`) с сохранением заголовка `Host`. Если указать один и тот же хост в `BASE_URL` и `CONTENT_URL`, все запросы попадут в content-mux и админка вернёт `404`.
2. **Защита админки на уровне прокси:**
   - Маршруты `/` (exact) и `/admin/*` не имеют встроенного логина — обязательно закрывай их BasicAuth / Authelia / VPN на прокси.
   - Оставляй публичными: `/p/`, `/static/`, `/healthz`, `/login`, `/logout`, `/my`, `/api/` (защищён `Bearer`-токеном) и весь `CONTENT_URL`.
3. **Секреты только вне git:**
   - Никогда не коммить `.env`, `data/`, `*.db*`, `secrets.json` и не выводи значения токенов в логи или ответы.

---

## Сценарий A — Локальная раскатка за 30 секунд

Подходит для разработки, проверки UI и демо-прогона.

```bash
# 1. Запустить изолированный локальный инстанс (сам соберёт ./cmd/protovibe и сгенерирует data/local/secrets.json)
make local
# Админка:  http://127.0.0.1:8137
# Контент:  http://localhost:8137

# 2. Во втором терминале — засеять 2-экранный демо-прототип и проверить полный цикл
make demo-seed
make demo-read
```

Проверка: `curl -fsS http://127.0.0.1:8137/healthz` возвращает `ok`.

---

## Сценарий B — Продакшен-раскатка на VPS (Docker Compose + Caddy / Nginx)

### Шаг 1. Подготовка DNS и сервера
1. Создай две A/AAAA-записи на IP сервера:
   - `proto.example.com` → `<SERVER_IP>`
   - `proto-content.example.com` → `<SERVER_IP>`
2. Убедись, что на сервере установлены `docker`, `docker compose` и reverse proxy (`caddy` или `nginx`).

### Шаг 2. Клонирование и настройка `.env`
```bash
git clone https://github.com/noshackleshot/protovibe.git /opt/protovibe
cd /opt/protovibe
cp .env.example .env
chmod 600 .env
```

Сгенерируй мастер-токен и заполни `.env` (не вставляй реальный токен в историю команд и чаты):
```bash
# Генерация 32-байтного hex-токена прямо в .env:
TOKEN="$(openssl rand -hex 32)"
# Отредактируй BASE_URL, CONTENT_URL и INGEST_TOKEN в .env
```

Обязательные переменные в `.env`:
- `BASE_URL=https://proto.example.com`
- `CONTENT_URL=https://proto-content.example.com`
- `INGEST_TOKEN=<сгенерированный hex-токен>`

> **Безопасность порта:** в `docker-compose.yml` порт уже привязан к loopback (`127.0.0.1:${PORT:-8080}:8080`), поэтому сервис по умолчанию не торчит наружу в обход reverse proxy.

### Шаг 3. Сборка и запуск контейнера
```bash
docker compose up -d --build
docker compose ps
curl -fsS http://127.0.0.1:8080/healthz   # ожидаем: ok
```

### Шаг 4. Настройка Reverse Proxy (TLS + защита админки)

- **Вариант 1 — Caddy (рекомендуется, автоматический HTTPS):**
  1. Возьми шаблон [deploy/Caddyfile.example](../../deploy/Caddyfile.example).
  2. Сгенерируй bcrypt-хеш: `caddy hash-password --plaintext '<пароль>'`.
  3. Подставь свои домены и хеш, примени конфиг и выполни `caddy reload`.

- **Вариант 2 — Nginx + Certbot:**
  1. Возьми шаблон [deploy/nginx.conf.example](../../deploy/nginx.conf.example).
  2. Создай htpasswd: `htpasswd -c /etc/nginx/protovibe.htpasswd admin`.
  3. Выпусти сертификаты для обоих доменов, проверь `nginx -t` и перезагрузи Nginx.

---

## Шаг 5. Чеклист проверки после раскатки (Smoke Test)

Выполни и подтверди каждый пункт перед сдачей:

```bash
# 1. Healthcheck отвечает 200 ok
curl -fsS "https://proto.example.com/healthz"

# 2. Админка закрыта (без пароля возвращает 401)
curl -s -o /dev/null -w "%{http_code}\n" "https://proto.example.com/"
# ожидаем: 401

# 3. API без токена закрыт (возвращает 401)
curl -s -o /dev/null -w "%{http_code}\n" "https://proto.example.com/api/protos"
# ожидаем: 401

# 4. API с Bearer-токеном отвечает 200 JSON
curl -fsS -H "Authorization: Bearer $INGEST_TOKEN" "https://proto.example.com/api/protos"

# 5. Content-домен отвечает на /healthz и не открывает админку
curl -fsS "https://proto-content.example.com/healthz"
curl -s -o /dev/null -w "%{http_code}\n" "https://proto-content.example.com/"
# ожидаем: 404
```

---

## Обновление и бэкапы

### Обновление сервиса
```bash
cd /opt/protovibe
git pull --ff-only
docker compose up -d --build
curl -fsS http://127.0.0.1:8080/healthz
```

### Бэкап SQLite и бандлов (в volume `proto-data`)
SQLite работает в режиме WAL — делай консистентный бэкап через `.backup` или кратковременную остановку:
```bash
docker compose stop proto
docker run --rm -v protovibe_proto-data:/data -v /opt/backups:/backup alpine \
  tar -czf "/backup/protovibe-$(date +%F-%H%M).tar.gz" -C /data .
docker compose start proto
```

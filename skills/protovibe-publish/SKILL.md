---
name: protovibe-publish
description: Работа AI-агента с сервисом ProtoVibe — скачивание версий прототипа, внесение правок в HTML, публикация новых версий и веток, разбор конфликтов HTTP 409, чтение и закрытие пин-комментариев через HTTP API. Используй, когда агент правит и публикует кликабельные прототипы в ProtoVibe.
---

# ProtoVibe — Скил публикации и ревью прототипов

## Безопасность кредов

Все команды ниже используют две переменные окружения:
- `PROTO_URL` — базовый URL сервиса (например, `https://proto.example.com` или `http://127.0.0.1:8137`).
- `PROTO_TOKEN` — мастер-токен (`INGEST_TOKEN`) или личный токен ревьюера (`proto_...`).

**Правила:**
- Никогда не записывай `PROTO_TOKEN` в файлы репозитория, коммиты или ответы пользователю.
- Если окружение запускает каждую команду в новом процессе без наследования экспорта, передавай `PROTO_URL` и `PROTO_TOKEN` в рамках одной команды.

---

## 1. Посмотреть прототипы, ветки и открытые комментарии

```bash
# Список прототипов (доступно для мастер-токена)
curl -fsS -H "Authorization: Bearer $PROTO_TOKEN" \
  "$PROTO_URL/api/protos"

# Детали конкретного прототипа: версии, ветки и головы (heads)
curl -fsS -H "Authorization: Bearer $PROTO_TOKEN" \
  "$PROTO_URL/api/protos/$SLUG"

# Открытые пин-комментарии ревьюеров
curl -fsS -H "Authorization: Bearer $PROTO_TOKEN" \
  "$PROTO_URL/api/protos/$SLUG/comments?status=open"
```

---

## 2. Скачать нужную версию (`vN`)

```bash
mkdir -p work-proto/dist
curl -fsS -H "Authorization: Bearer $PROTO_TOKEN" \
  "$PROTO_URL/api/protos/$SLUG/versions/$VERSION/bundle" \
  -o work-proto/source.tar.gz
tar -xzf work-proto/source.tar.gz -C work-proto/dist
```

**Устройство HTML-прототипа:**
- Точка входа — `work-proto/dist/index.html`.
- Прототип запускается в sandbox-iframe на отдельном origin (`CONTENT_URL`): без сетевых API-запросов и `localStorage`. Ассеты клади рядом в `dist/` или встраивай data URI.
- Экраны размечаются атрибутом `data-screen="<id>"`, переходы — `data-go="<id>"`.
- Встроенный мост отправляет в родительский вьюер события `proto:ready` и `proto:screen`, чтобы тулбар знал активный экран (см. `examples/review-demo/index.html` и [docs/PROTOCOL.md](../../docs/PROTOCOL.md)).

---

## 3. Опубликовать новую версию или ветку

Создай `work-proto/manifest.json`:

```json
{
  "project": "my-product",
  "title": "Название прототипа",
  "platform": "mobile",
  "start": "home",
  "screens": [
    { "id": "home", "title": "Главная" }
  ],
  "branch": "feature-dark",
  "from": 1,
  "note": "Тёмная тема и обновлённая кнопка заказа"
}
```

Правила манифеста:
- `branch` — имя ветки (`main` для основной ветки мастер-токеном; для личного токена ревьюера — своя ветка в нижнем регистре, публикация в `main` и чужие ветки запрещена → `403`).
- `from` — номер версии, от которой ты ответвился или которую правил.
- `note` — краткое человекочитаемое описание изменений (обязательно осмысленное, не заглушка).
- `platform` — `mobile` или `web` (видеоролики `.mp4`/`.webm` публикуются внутри HTML-обёртки с `mobile` или `web`).

Упакуй и опубликуй:

```bash
COPYFILE_DISABLE=1 tar -czf work-proto/bundle.tar.gz -C work-proto/dist .
curl -sS -X POST \
  -H "Authorization: Bearer $PROTO_TOKEN" \
  -F manifest=@work-proto/manifest.json \
  -F bundle=@work-proto/bundle.tar.gz \
  -w '\nHTTP %{http_code}\n' \
  "$PROTO_URL/api/protos/$SLUG/versions"
```

- **HTTP `201`**: публикация прошла; в JSON-ответе приходят `version`, `branch`, `parent`, `url`, `version_url`. Обнови `from` на новый `version`.
- **HTTP `409`**: голова ветки ушла вперёд. **Не перезаписывай вслепую** — скачай указанную в ответе новую голову ветки, перенеси правки поверх неё и повтори публикацию с актуальным `from`.

---

## 4. Закрыть исправленный комментарий (мастер-токен)

После публикации версии с исправлением отметь решённый комментарий и добавь короткий ответ:

```bash
curl -fsS -X POST \
  -H "Authorization: Bearer $PROTO_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"reply":"Исправлено в v4: тёмная тема и обновлённая кнопка."}' \
  "$PROTO_URL/api/comments/$COMMENT_ID/resolve"
```

---

## 5. Полная спецификация

Все эндпоинты, коды ошибок, схема `postMessage`-протокола, ротация токенов и права ревьюеров описаны в [docs/PROTOCOL.md](../../docs/PROTOCOL.md).

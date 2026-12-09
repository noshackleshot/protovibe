.PHONY: help test build local demo-seed demo-read map docker-up docker-down clean

BINARY ?= bin/protovibe
PORT ?= 8137

help: ## Показать доступные команды
	@grep -E '^[a-zA-Z0-9_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-14s\033[0m %s\n", $$1, $$2}'

test: ## Запустить все Go-тесты без кэша
	go test -count=1 ./...

build: ## Собрать бинарник в bin/protovibe
	@mkdir -p $(dir $(BINARY))
	go build -trimpath -ldflags="-s -w" -o $(BINARY) ./cmd/protovibe

local: ## Собрать и запустить локально на loopback (127.0.0.1:$(PORT) + localhost:$(PORT))
	python3 scripts/run-local.py --port $(PORT)

demo-seed: ## Опубликовать 2-экранный демо-прототип на локальный сервер
	python3 scripts/demo.py --base http://127.0.0.1:$(PORT) seed

demo-read: ## Показать текущие версии и комментарии демо-прототипа
	python3 scripts/demo.py --base http://127.0.0.1:$(PORT) read

map: ## Пересобрать React Flow бандл карты версий в internal/server/static/
	cd web/map && npm ci && npm run build

docker-up: ## Собрать и поднять контейнер через Docker Compose
	docker compose up -d --build

docker-down: ## Остановить Docker Compose
	docker compose down

clean: ## Удалить локальный бинарник (не трогая data/)
	rm -rf bin/

# OpenSI Health. `make dev` gives a complete local site with no API keys.
TAILWIND ?= .local/bin/tailwindcss
TAILWIND_VERSION ?= v3.4.17
COMPOSE ?= docker compose
STATICCHECK_VERSION ?= v0.8.2

.PHONY: dev run seed migrate build css css-watch test itest lint vet staticcheck tools db-up db-down clean

## dev: MySQL + migrations + 30 days of sample data + the server with simulated probes
dev: db-up css build
	./bin/opensi seed
	MODE=dev ./bin/opensi

## run: the server against whatever DB_* in configs/.env points at (no simulation)
run: css build
	./bin/opensi

seed: build
	./bin/opensi seed

migrate: build
	./bin/opensi migrate

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/opensi ./cmd/opensi

## css: build web/static/app.css with the standalone Tailwind CLI (no Node)
css: $(TAILWIND)
	$(TAILWIND) -c web/tailwind.config.js -i web/input.css -o web/static/app.css --minify

css-watch: $(TAILWIND)
	$(TAILWIND) -c web/tailwind.config.js -i web/input.css -o web/static/app.css --watch

$(TAILWIND):
	@mkdir -p $(dir $(TAILWIND))
	@os=$$(uname -s | tr A-Z a-z | sed 's/darwin/macos/'); arch=$$(uname -m | sed 's/x86_64/x64/;s/aarch64/arm64/'); \
	echo "fetching tailwindcss $(TAILWIND_VERSION) for $$os-$$arch"; \
	curl -fsSL -o $(TAILWIND) https://github.com/tailwindlabs/tailwindcss/releases/download/$(TAILWIND_VERSION)/tailwindcss-$$os-$$arch; \
	chmod +x $(TAILWIND)

test:
	go test -count=1 -timeout 40m ./...

## itest: the store against a real MySQL and the binary as real processes (about 5 minutes)
itest:
	bash scripts/itest.sh

vet:
	go vet ./...

lint: vet staticcheck

## staticcheck: the pinned version, the one ci runs; bump it here on purpose
staticcheck:
	go run honnef.co/go/tools/cmd/staticcheck@$(STATICCHECK_VERSION) ./...

db-up:
	$(COMPOSE) up -d --wait mysql

db-down:
	$(COMPOSE) down

clean:
	rm -rf bin

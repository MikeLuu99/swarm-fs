REMOTE_STORAGE_CONFIG ?= $(CURDIR)/bin/local/storage.secret

GOLANGCI_LINT ?= $(if $(wildcard bin/golangci-lint),bin/golangci-lint,golangci-lint)

.PHONY: build test vet lint lint-fmt fmt worker-build worker-check test-linux test-neon-r2 test-deploy local-up local-down local-status local-logs dashboard-build dashboard-check dashboard

build:
	go build -o bin/swarm-fs .
	go build -o bin/swarm-file-system .
	go build -o bin/anton .
	go build -o bin/anton-fs .

test:
	go test -race ./...

vet:
	go vet ./...

lint:
	$(GOLANGCI_LINT) config verify
	$(GOLANGCI_LINT) run ./...

lint-fmt:
	$(GOLANGCI_LINT) fmt ./...

dashboard-build:
	npm --prefix dashboard ci --no-audit --no-fund
	npm --prefix dashboard run build

dashboard-check:
	npm --prefix dashboard run check

dashboard: build dashboard-build
	bin/swarm-fs dashboard

fmt:
	go fmt ./...

worker-build:
	docker build -f deploy/Dockerfile.worker -t anton-fs-worker .

worker-check:
	docker run --rm --mount type=bind,source="$(CURDIR)/.env",target=/run/anton-fs/storage.env,readonly anton-fs-worker

test-linux: worker-build
	bash scripts/test-linux.sh

# Manual only: writes/deletes a unique test namespace on the configured dev DFS.
test-neon-r2: worker-build
	bash scripts/test-neon-r2.sh "$(REMOTE_STORAGE_CONFIG)"

test-deploy:
	python3 scripts/test-prepare-fly.py
	python3 scripts/test-worker-scripts.py
	bash -n scripts/test-linux.sh
	bash -n deploy/fly/entrypoint.sh
	bash -n scripts/test-neon-r2.sh

# Storage settings are mounted as private files, never Compose interpolation.
local-up:
	docker compose --env-file /dev/null -f deploy/compose.local.yaml up --build --detach --wait --wait-timeout 180

local-down:
	docker compose --env-file /dev/null -f deploy/compose.local.yaml down --timeout 30

local-status:
	docker compose --env-file /dev/null -f deploy/compose.local.yaml ps

local-logs:
	docker compose --env-file /dev/null -f deploy/compose.local.yaml logs --tail 50 gateway

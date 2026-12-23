RUNTIME_REQUIREMENTS ?= deploy/runtime/requirements-base.lock
RUNTIME_IMAGE ?= swarm-fs-runtime:cpu

REMOTE_STORAGE_CONFIG ?= $(CURDIR)/bin/local/storage.secret

GOLANGCI_LINT ?= $(if $(wildcard bin/golangci-lint),bin/golangci-lint,golangci-lint)
ANTISLOP = go run github.com/JacobJNilsson/anti-slop-go/cmd/antislop@v1.5.0

.PHONY: runtime-build test-ml-cpu test-ml-neon-r2 build test verify vet lint lint-antislop lint-antislop-audit lint-fmt fmt worker-build worker-check test-linux test-neon-r2 test-deploy local-up local-down local-status local-logs dashboard-build dashboard-check dashboard

build:
	go build -o bin/swarm-fs .
	go build -o bin/swarm-file-system .
	go build -o bin/anton .
	go build -o bin/anton-fs .

test:
	go test -race ./...

verify:
	bash scripts/verify.sh

vet:
	go vet ./...

lint: lint-antislop
	$(GOLANGCI_LINT) config verify
	$(GOLANGCI_LINT) run ./...

lint-antislop:
	$(ANTISLOP) -safetyassert -nountypedmap -noanyparam -nointerfacereturn -justifypanic \
		-noanyreturn -nolaundering -noadhoctypeswitch -noreflect -nomonkeypatch -noerrorassert ./...

lint-antislop-audit:
	$(ANTISLOP) ./...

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

.PHONY: bench-telemetry-neon-r2
bench-telemetry-neon-r2:
	SWARM_TELEMETRY_SAMPLES=$${SWARM_TELEMETRY_SAMPLES:-8} bash scripts/test-ml-cpu.sh "$(REMOTE_STORAGE_CONFIG)"

runtime-build:
	docker build -f deploy/Dockerfile.runtime --build-arg RUNTIME_REQUIREMENTS="$(RUNTIME_REQUIREMENTS)" -t "$(RUNTIME_IMAGE)" .

test-ml-cpu:
	bash scripts/test-ml-cpu.sh

# Manual only: creates and retains a unique training namespace on the dev DFS.
test-ml-neon-r2:
	bash scripts/test-ml-cpu.sh "$(REMOTE_STORAGE_CONFIG)"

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
	python3 scripts/test-release-install.py
	sh -n scripts/install.sh
	bash -n scripts/test-linux.sh
	bash -n deploy/fly/entrypoint.sh
	bash -n scripts/test-neon-r2.sh
	bash -n scripts/test-ml-cpu.sh
	bash -n scripts/test-host-demo.sh
	sh -n scripts/test-host-reviewer.sh
	bash -n scripts/verify.sh
	bash -n deploy/runtime/setup.sh

# Storage settings are mounted as private files, never Compose interpolation.
local-up:
	docker compose --env-file /dev/null -f deploy/compose.local.yaml up --build --detach --wait --wait-timeout 180

local-down:
	docker compose --env-file /dev/null -f deploy/compose.local.yaml down --timeout 30

local-status:
	docker compose --env-file /dev/null -f deploy/compose.local.yaml ps

local-logs:
	docker compose --env-file /dev/null -f deploy/compose.local.yaml logs --tail 50 gateway

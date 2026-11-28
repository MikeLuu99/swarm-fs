.PHONY: build test vet fmt worker-build worker-check test-linux test-deploy local-up local-down local-status local-logs

build:
	go build -o bin/anton-fs .

test:
	go test -race ./...

vet:
	go vet ./...

fmt:
	go fmt ./...

worker-build:
	docker build -f deploy/Dockerfile.worker -t anton-fs-worker .

worker-check:
	docker run --rm --mount type=bind,source="$(CURDIR)/.env",target=/run/anton-fs/storage.env,readonly anton-fs-worker

test-linux: worker-build
	bash scripts/test-linux.sh

test-deploy:
	python3 scripts/test-prepare-fly.py
	bash -n deploy/fly/entrypoint.sh

# Storage settings are mounted as private files, never Compose interpolation.
local-up:
	docker compose --env-file /dev/null -f deploy/compose.local.yaml up --build --detach --wait --wait-timeout 180

local-down:
	docker compose --env-file /dev/null -f deploy/compose.local.yaml down --timeout 30

local-status:
	docker compose --env-file /dev/null -f deploy/compose.local.yaml ps

local-logs:
	docker compose --env-file /dev/null -f deploy/compose.local.yaml logs --tail 50 gateway

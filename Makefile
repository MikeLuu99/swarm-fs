.PHONY: build test vet fmt worker-build worker-check test-linux test-deploy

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

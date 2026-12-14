GO_TAGS    := sqlite_fts5
BIN        := dist/onzoku
IMAGE      := onzoku:local
KIKITE_DIR ?= ../kikite
WEB_DIST   := internal/webclient/dist

VERSION   ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT    ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
BUILDDATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS   := -s -w \
	-X github.com/pulsar-dt/onzoku/internal/subsonic.Version=$(VERSION) \
	-X github.com/pulsar-dt/onzoku/internal/subsonic.GitCommit=$(COMMIT) \
	-X github.com/pulsar-dt/onzoku/internal/subsonic.BuildDate=$(BUILDDATE)

.PHONY: build build-full frontend run run-full test test-full vet lint conformance docker docker-full docker-debug smoke ci clean

build:
	go build -tags "$(GO_TAGS)" -trimpath -ldflags "$(LDFLAGS)" -o $(BIN) ./cmd/main

frontend:
	@test -f "$(KIKITE_DIR)/pubspec.yaml" || { echo "kikite repo not found at KIKITE_DIR=$(KIKITE_DIR)"; exit 1; }
	cd "$(KIKITE_DIR)" && flutter build web --release
	rm -rf "$(WEB_DIST)"
	mkdir -p "$(WEB_DIST)"
	cp -r "$(KIKITE_DIR)/build/web/." "$(WEB_DIST)/"
	rm -f "$(WEB_DIST)/Dockerfile" "$(WEB_DIST)/nginx.conf" "$(WEB_DIST)/.last_build_id"

build-full: frontend
	go build -tags "$(GO_TAGS) embed_web" -trimpath -ldflags "$(LDFLAGS)" -o $(BIN) ./cmd/main

run: build
	./$(BIN)

run-full: build-full
	./$(BIN)

test:
	go test -race -tags $(GO_TAGS) ./...

test-full: frontend
	go test -race -tags "$(GO_TAGS) embed_web" ./...

vet:
	go vet -tags $(GO_TAGS) ./...

lint:
	golangci-lint run --build-tags "$(GO_TAGS)" ./...

# Run conformance checks against ONZOKU_URL (default http://localhost:4100).
conformance:
	sh docs/conformance/conformance.sh all

docker:
	docker build --target runtime -t $(IMAGE) \
		--build-arg ONZOKU_VERSION=$(VERSION) \
		--build-arg ONZOKU_COMMIT=$(COMMIT) \
		--build-arg ONZOKU_BUILDDATE=$(BUILDDATE) .

docker-full: frontend
	docker build --target runtime -t $(IMAGE) \
		--build-arg ONZOKU_TAGS="$(GO_TAGS) embed_web" \
		--build-arg ONZOKU_VERSION=$(VERSION) \
		--build-arg ONZOKU_COMMIT=$(COMMIT) \
		--build-arg ONZOKU_BUILDDATE=$(BUILDDATE) .

docker-debug:
	docker build --target debug -t onzoku:debug \
		--build-arg ONZOKU_VERSION=$(VERSION) \
		--build-arg ONZOKU_COMMIT=$(COMMIT) \
		--build-arg ONZOKU_BUILDDATE=$(BUILDDATE) .

smoke: docker
	@set -e; \
	trap 'docker rm -f onzoku-smoke >/dev/null 2>&1 || true' EXIT; \
	docker rm -f onzoku-smoke >/dev/null 2>&1 || true; \
	docker run -d --name onzoku-smoke -e ONZOKU_DB=sqlite -p 4100:4100 $(IMAGE); \
	for i in $$(seq 1 50); do \
		if curl -sf -o /dev/null "http://localhost:4100/rest/ping.view?c=smoke&v=1.16.1&u=admin&p=password&f=json"; then break; fi; \
		sleep 0.5; \
	done; \
	curl -sf -o /dev/null "http://localhost:4100/rest/ping.view?c=smoke&v=1.16.1&u=admin&p=password&f=json"; \
	docker stop onzoku-smoke; \
	code=$$(docker wait onzoku-smoke); \
	echo "container exit code: $$code"; \
	test "$$code" = "0"

ci: vet lint test smoke

clean:
	rm -rf dist $(WEB_DIST)

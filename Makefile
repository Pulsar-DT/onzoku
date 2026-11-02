GO_TAGS  := sqlite_fts5
BIN      := dist/lyra
IMAGE    := lyra:local

.PHONY: build run test vet lint conformance docker docker-debug smoke ci clean

build:
	go build -tags $(GO_TAGS) -trimpath -ldflags "-s -w" -o $(BIN) ./cmd/main

run: build
	./$(BIN)

test:
	go test -tags $(GO_TAGS) ./...

vet:
	go vet -tags $(GO_TAGS) ./...

lint:
	golangci-lint run ./...

# Conformance v1 (docs/milestones/m0-foundation.md §4) against a running
# server — default http://localhost:4100, override with LYRA_URL.
conformance:
	sh docs/conformance/conformance.sh all

# Final images: `runtime` = FROM scratch (default, ~10 MB); `debug` =
# alpine with a shell for `docker exec` (same static binary).
docker:
	docker build --target runtime -t $(IMAGE) .

docker-debug:
	docker build --target debug -t lyra:debug .

# Container boot/SIGTERM smoke (CI-automated per M0 process delta):
# build image, run from empty volume, ping on 4100, SIGTERM, exit 0.
smoke: docker
	docker run -d --name lyra-smoke -p 4100:4100 $(IMAGE)
	@for i in $$(seq 1 50); do \
		if curl -sf -o /dev/null "http://localhost:4100/rest/ping.view?c=smoke&v=1.16.1&u=admin&p=password&f=json"; then break; fi; \
		sleep 0.5; \
	done
	@curl -sf -o /dev/null "http://localhost:4100/rest/ping.view?c=smoke&v=1.16.1&u=admin&p=password&f=json"
	docker stop lyra-smoke
	code=$$(docker wait lyra-smoke); docker rm -f lyra-smoke >/dev/null
	@echo "container exit code: $$code"
	@test "$$code" = "0"

ci: vet lint test smoke

clean:
	rm -rf dist

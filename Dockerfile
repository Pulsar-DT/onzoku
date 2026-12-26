# syntax=docker/dockerfile:1
# Multi-stage static cgo/SQLite FTS5 build with embedded Kikite Web SPA.
# Kikite Web image only contains static HTML/JS/WASM assets (published as linux/amd64).
ARG KIKITE_WEB_IMAGE=ghcr.io/pulsar-dt/kikite:latest
FROM --platform=linux/amd64 ${KIKITE_WEB_IMAGE} AS kikite-web

FROM golang:1.26-alpine AS build
RUN apk add --no-cache gcc musl-dev
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download
COPY --from=kikite-web /usr/share/nginx/html/ /kikite-web/
COPY . .
ARG ONZOKU_TAGS="sqlite_fts5 embed_web"
ARG ONZOKU_VERSION=dev
ARG ONZOKU_COMMIT=unknown
ARG ONZOKU_BUILDDATE=1970-01-01T00:00:00Z
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    if [ ! -f internal/webclient/dist/index.html ]; then \
      rm -rf internal/webclient/dist && cp -r /kikite-web internal/webclient/dist; \
    fi && \
    CGO_ENABLED=1 GOOS=linux go build -tags "${ONZOKU_TAGS}" -trimpath \
    -ldflags "-s -w -extldflags -static \
        -X github.com/pulsar-dt/onzoku/internal/subsonic.Version=${ONZOKU_VERSION} \
        -X github.com/pulsar-dt/onzoku/internal/subsonic.GitCommit=${ONZOKU_COMMIT} \
        -X github.com/pulsar-dt/onzoku/internal/subsonic.BuildDate=${ONZOKU_BUILDDATE}" \
    -o /out/onzoku ./cmd/main \
    && mkdir -p /out/data

FROM scratch AS bin
COPY --from=build /out/onzoku /onzoku

FROM alpine:3.22 AS debug
RUN addgroup -g 1000 onzoku && adduser -u 1000 -G onzoku -s /sbin/nologin -D onzoku
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build --chown=1000:1000 /out/onzoku /usr/local/bin/onzoku
COPY --from=build --chown=1000:1000 /out/data/ /data/
USER onzoku
WORKDIR /data
ENV ONZOKU_DATA=/data
EXPOSE 4100
VOLUME ["/data"]
HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 \
    CMD wget -q -O /dev/null "http://127.0.0.1:${ONZOKU_PORT:-4100}/healthz" || exit 1
ENTRYPOINT ["/usr/local/bin/onzoku"]

FROM alpine:3.22 AS tagger-venv
RUN apk add --no-cache python3 py3-pip python3-dev gcc g++ musl-dev libffi-dev rust cargo \
    && python3 -m venv /opt/tagger-venv \
    && /opt/tagger-venv/bin/pip install --no-cache-dir --upgrade pip \
    && /opt/tagger-venv/bin/pip install --no-cache-dir beets pyacoustid requests \
    && /opt/tagger-venv/bin/python -c "import beets, mediafile, acoustid, requests; print('beets', beets.__version__)"

FROM alpine:3.22 AS runtime
RUN apk add --no-cache ca-certificates tzdata ffmpeg mpv python3 py3-pip chromaprint \
    && addgroup -g 1000 onzoku \
    && adduser -u 1000 -G onzoku -s /sbin/nologin -D onzoku
COPY --from=build --chown=1000:1000 /out/onzoku /usr/local/bin/onzoku
COPY --from=build --chown=1000:1000 /out/data/ /data/
COPY --from=tagger-venv /opt/tagger-venv /opt/tagger-venv
USER onzoku
WORKDIR /data
ENV ONZOKU_DATA=/data \
    ONZOKU_TAGGER_PYTHON=/opt/tagger-venv/bin/python
EXPOSE 4100
VOLUME ["/data"]
HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 \
    CMD wget -q -O /dev/null "http://127.0.0.1:${ONZOKU_PORT:-4100}/healthz" || exit 1
ENTRYPOINT ["/usr/local/bin/onzoku"]

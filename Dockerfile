# Multi-stage static cgo/SQLite FTS5 build.
FROM golang:1.26-alpine AS build
RUN apk add --no-cache gcc musl-dev make
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG ONZOKU_TAGS=sqlite_fts5
ARG ONZOKU_VERSION=dev
ARG ONZOKU_COMMIT=unknown
ARG ONZOKU_BUILDDATE=1970-01-01T00:00:00Z
RUN CGO_ENABLED=1 GOOS=linux go build -tags "${ONZOKU_TAGS}" -trimpath \
    -ldflags "-s -w -extldflags -static \
        -X github.com/rapidfuge/onzoku/internal/subsonic.Version=$${ONZOKU_VERSION} \
        -X github.com/rapidfuge/onzoku/internal/subsonic.GitCommit=$${ONZOKU_COMMIT} \
        -X github.com/rapidfuge/onzoku/internal/subsonic.BuildDate=$${ONZOKU_BUILDDATE}" \
    -o /out/onzoku ./cmd/main \
    && mkdir -p /out/data

FROM alpine:3.22 AS debug
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build --chown=1000:1000 /out/onzoku /usr/local/bin/onzoku
COPY --from=build --chown=1000:1000 /out/data/ /data/
RUN addgroup -g 1000 onzoku && adduser -u 1000 -G onzoku -s /sbin/nologin -D onzoku
USER onzoku
WORKDIR /data
ENV ONZOKU_DATA=/data
EXPOSE 4100
VOLUME ["/data"]
ENTRYPOINT ["/usr/local/bin/onzoku"]

FROM alpine:3.22 AS runtime
RUN apk add --no-cache ca-certificates tzdata ffmpeg mpv \
    && addgroup -g 1000 onzoku \
    && adduser -u 1000 -G onzoku -s /sbin/nologin -D onzoku
COPY --from=build --chown=1000:1000 /out/onzoku /usr/local/bin/onzoku
COPY --from=build --chown=1000:1000 /out/data/ /data/
USER onzoku
WORKDIR /data
ENV ONZOKU_DATA=/data
EXPOSE 4100
VOLUME ["/data"]
ENTRYPOINT ["/usr/local/bin/onzoku"]

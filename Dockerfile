# Lyra — OpenSubsonic server.
#
# Multi-stage build: cgo (mattn/go-sqlite3 amalgamation, FTS5) on musl,
# FULLY STATICALLY linked (-extldflags -static), so the runtime image can
# be `FROM scratch`: no loader, no libc, no shell — just the binary and
# the CA bundle (CGO Go reads the system trust store for TLS; M5/M6
# need it for MusicBrainz/AcousticBrainz/AudioMuse).
#
#   make docker        -> runtime target (scratch)  -> lyra:local
#   make docker-debug  -> debug target   (alpine)   -> lyra:debug
#                        (same static binary + shell for `docker exec` debugging)
FROM golang:1.26-alpine AS build
RUN apk add --no-cache gcc musl-dev make
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=1 GOOS=linux go build -tags sqlite_fts5 -trimpath \
    -ldflags "-s -w -extldflags -static" \
    -o /out/lyra ./cmd/main \
    && mkdir -p /out/data

# Debug variant: same binary on alpine — shell, apk, busybox for exec.
FROM alpine:3.22 AS debug
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build --chown=1000:1000 /out/lyra /usr/local/bin/lyra
COPY --from=build --chown=1000:1000 /out/data/ /data/
RUN addgroup -g 1000 lyra && adduser -u 1000 -G lyra -s /sbin/nologin -D lyra
USER lyra
WORKDIR /data
ENV LYRA_DATA=/data
EXPOSE 4100
VOLUME ["/data"]
ENTRYPOINT ["/usr/local/bin/lyra"]

# Final: scratch. ~10 MB vs ~28 MB for the alpine runtime.
# No shell: debug with logs ($DATA/logs/lyra.log, in-memory ring -> M7
# admin API) or use the debug target.
FROM scratch AS runtime
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build --chown=1000:1000 /out/lyra /usr/local/bin/lyra
COPY --from=build --chown=1000:1000 /out/data/ /data/
USER 1000:1000
WORKDIR /data
ENV LYRA_DATA=/data
EXPOSE 4100
VOLUME ["/data"]
ENTRYPOINT ["/usr/local/bin/lyra"]

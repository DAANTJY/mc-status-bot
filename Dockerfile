# syntax=docker/dockerfile:1
# Images are pinned to a concrete version AND digest. Update both together (see README "Updates").
ARG GO_IMAGE=golang:1.27.5-trixie@sha256:0927a69e8e51ee2a7c8a9eebd81faf0dc9b363f3192a7e84f8c9b41635565f3c
# distroless/static: no shell or package manager; includes CA certificates and tzdata; runs as UID 65532.
ARG RUNTIME_IMAGE=gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

# --- build (runs on the build machine and cross-compiles for the target platform)
FROM --platform=$BUILDPLATFORM ${GO_IMAGE} AS build
WORKDIR /src
ENV CGO_ENABLED=0 GOTOOLCHAIN=local GOFLAGS=-trimpath
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download && go mod verify
COPY cmd ./cmd
COPY internal ./internal
ARG VERSION=dev
ARG COMMIT=unknown
ARG TARGETOS
ARG TARGETARCH
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-amd64} go build -ldflags="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT}" -o /out/mc-status-bot ./cmd/mc-status-bot \
 && mkdir -p /out/data

# --- tests (never shipped)
FROM build AS test
ENV CGO_ENABLED=1
COPY Dockerfile docker-compose.yml .dockerignore .gitignore .env.example ./
CMD ["go", "test", "-race", "-count=1", "./..."]

# --- runtime
FROM ${RUNTIME_IMAGE} AS runtime
COPY --from=build --chown=65532:65532 /out/data /data
COPY --from=build /out/mc-status-bot /usr/local/bin/mc-status-bot
USER 65532:65532
ENV DATABASE_PATH=/data/mc-status-bot.sqlite3 \
    HEALTH_FILE=/tmp/mc-status-bot-health.json \
    WEB_LISTEN_ADDRESS=0.0.0.0:8080 \
    GOMEMLIMIT=100MiB
# Documentation only; compose publishes it to 127.0.0.1 exclusively.
EXPOSE 8080
STOPSIGNAL SIGTERM
HEALTHCHECK --interval=30s --timeout=5s --start-period=30s --retries=3 CMD ["/usr/local/bin/mc-status-bot", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/mc-status-bot"]

# syntax=docker/dockerfile:1.7

ARG GO_VERSION=1.27
ARG RUNTIME_IMAGE=gcr.io/distroless/static-debian13:nonroot

FROM golang:${GO_VERSION}-trixie AS build

# g++ for the static libstdc++ the FFmpeg archive links against
RUN apt-get update \
 && apt-get install -y --no-install-recommends g++ \
 && rm -rf /var/lib/apt/lists/*

WORKDIR /src

COPY third_party/ffmpeg-statigo third_party/ffmpeg-statigo
RUN test -f third_party/ffmpeg-statigo/go.mod || { \
      echo "third_party/ffmpeg-statigo is empty: run 'git submodule update --init' first" >&2; exit 1; }
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=secret,id=github_token \
    cd third_party/ffmpeg-statigo \
 && GITHUB_TOKEN="$(cat /run/secrets/github_token 2>/dev/null || true)" \
    GOFLAGS=-tags=embedded go run ./cmd/download-lib

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY cmd ./cmd
COPY internal ./internal

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=1 go build \
      -tags embedded,netgo,osusergo \
      -trimpath \
      -ldflags '-s -w -linkmode external -extldflags "-static"' \
      -o /out/vorleser ./cmd/vorleser \
 && mkdir -p /out/data

FROM ${RUNTIME_IMAGE}

COPY --from=build /out/vorleser /usr/local/bin/vorleser
COPY --from=build --chown=65532:65532 /out/data /data

ENV DATA_DIR=/data \
    HTTP_ADDR=:8080

EXPOSE 8080
VOLUME ["/data"]
USER 65532:65532

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD ["/usr/local/bin/vorleser", "healthcheck"]

ENTRYPOINT ["/usr/local/bin/vorleser"]

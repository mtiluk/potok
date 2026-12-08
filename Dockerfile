# syntax=docker/dockerfile:1

# Build a static potokd. The SQLite driver is pure Go, so no cgo is needed
# and the binary runs on a minimal base image.
FROM --platform=$BUILDPLATFORM golang:1.25 AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY cmd ./cmd
COPY internal ./internal
COPY migrations ./migrations
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w" -o /out/potokd ./cmd/potokd

# The data folder, created here because the runtime image has no shell.
RUN mkdir -p /out/data/blobs

# Distroless: no shell or package manager, runs as an unprivileged user.
FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=build /out/potokd /usr/local/bin/potokd
COPY --from=build --chown=nonroot:nonroot /out/data /data

ENV ADDR=:8080 \
    DATA_DIR=/data/blobs \
    DATABASE_URL=/data/potok.db \
    ALLOW_REGISTRATION=false

EXPOSE 8080
VOLUME /data
USER nonroot:nonroot

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD ["/usr/local/bin/potokd", "healthcheck"]

ENTRYPOINT ["/usr/local/bin/potokd"]

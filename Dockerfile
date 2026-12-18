# syntax=docker/dockerfile:1

# Builds and tests run here so the host needs only Docker. The build stage runs on the
# host platform and cross-compiles for --platform (e.g. darwin/arm64).
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS base
WORKDIR /src
ENV CGO_ENABLED=0
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .

FROM base AS test
# Tests run as root so the chown steps are exercised; nginx workers run as www-data.
RUN getent group www-data >/dev/null || addgroup -S www-data; \
    getent passwd www-data >/dev/null || adduser -S -D -H -u 82 -G www-data www-data
# Fail, rather than skip, tests that need root.
ENV CERYX_TEST_REQUIRE_ROOT=1
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    go vet ./... && go test ./...

FROM base AS build
ARG TARGETOS TARGETARCH VERSION=dev
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    GOOS=$TARGETOS GOARCH=$TARGETARCH go build -ldflags "-s -w -X main.version=$VERSION" -o /out/ceryx ./cmd/ceryx

# Export with: docker buildx build --platform darwin/arm64 --output bin .
FROM scratch AS binary
COPY --from=build /out/ceryx /

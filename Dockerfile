ARG ALPINE_IMAGE=alpine:3@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf
ARG GO_IMAGE=golang:1.27-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280

# Cross-compile the static binary on the native build platform. Modules
# download into a cache mount, which stays out of the layers: fetching them
# again is faster than restoring them from a layer cache.
FROM --platform=$BUILDPLATFORM ${GO_IMAGE} AS go
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
ENV CGO_ENABLED=0 GOFLAGS=-trimpath GOOS=$TARGETOS GOARCH=$TARGETARCH
COPY go.mod go.sum ./

# The third-party packages the binary imports.
FROM go AS imports
COPY cmd/ cmd/
COPY internal/ internal/
RUN --mount=type=cache,target=/go/pkg/mod \
  go list -deps -f '{{if and .Module (not .Module.Main)}}{{.ImportPath}}{{end}}' ./cmd/ludock > /imports

# Compiling them and the standard library in their own layer keeps that work
# cached until the list changes, so a code change recompiles only Ludock.
FROM go AS build
COPY --from=imports /imports /imports
RUN --mount=type=cache,target=/go/pkg/mod go build $(cat /imports)
COPY cmd/ cmd/
COPY internal/ internal/
# Compile once so different VERSION builds only relink the binary.
RUN --mount=type=cache,target=/go/pkg/mod go list -export ./cmd/ludock
ARG VERSION=dev
RUN --mount=type=cache,target=/go/pkg/mod \
  go build -ldflags "-s -w -X main.version=${VERSION}" -o /out/ludock ./cmd/ludock

FROM ${ALPINE_IMAGE} AS runtime
# Helper containers reuse this image and run `ludock helper` directly.
RUN apk upgrade --no-cache
COPY --from=build /out/ludock /usr/local/bin/ludock

ENV LUDOCK_DATA_DIR=/data
# The Compose service has a read-only root filesystem and a private tmpfs.
ENV LUDOCK_SESSION_FILE=/tmp/ludock-session.json
VOLUME ["/data"]
EXPOSE 3000
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD ["/usr/local/bin/ludock", "healthcheck"]

ENTRYPOINT ["/usr/local/bin/ludock"]
CMD ["serve"]

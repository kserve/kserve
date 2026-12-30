# Build the inference-router binary
FROM golang:1.27.4 AS deps

WORKDIR /go/src/github.com/kserve/kserve
COPY go.mod  go.mod
COPY go.sum  go.sum
RUN --mount=type=cache,target=/go/pkg/mod \
    # Retry once: the module proxy resets streams mid-download, and go sets no timeout of its own.
    timeout -v 300 go mod download || timeout -v 300 go mod download

# ---- Build stage (parallel with license on BuildKit) ----
FROM deps AS builder

ARG CMD=router
ARG GOTAGS=""
# go build runs up to GOMAXPROCS compiles at once; lower it on memory-limited builders.
ARG GOMAXPROCS
COPY cmd/${CMD}/ cmd/${CMD}/
COPY pkg/    pkg/
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux GOFLAGS=-mod=readonly go build -tags "${GOTAGS}" -o router ./cmd/${CMD}

# ---- License stage (parallel with build on BuildKit) ----
FROM deps AS license

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go install github.com/google/go-licenses@v1.6.0

ARG CMD=router
ARG GOTAGS=""
# Scan what the builder stage compiles: build tags can pull in modules an untagged scan misses.
ENV GOFLAGS="'-tags=${GOTAGS}'"
COPY cmd/${CMD}/ cmd/${CMD}/
COPY pkg/    pkg/
COPY LICENSE LICENSE
RUN --mount=type=cache,target=/go/pkg/mod \
    go-licenses save --save_path /third_party/library ./cmd/${CMD}

# Copy the inference-router into a thin image
FROM gcr.io/distroless/static:nonroot
COPY --from=license /third_party /third_party
WORKDIR /ko-app
COPY --from=builder /go/src/github.com/kserve/kserve/router /ko-app/
ENTRYPOINT ["/ko-app/router"]

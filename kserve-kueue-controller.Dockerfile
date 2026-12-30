# Build the kserve-kueue controller binary. The module requires the root module through
# `replace github.com/kserve/kserve => ../`, so the build copies the root module too.
FROM golang:1.27.4 AS deps

WORKDIR /go/src/github.com/kserve/kserve
COPY go.mod go.sum ./
COPY kserve-kueue/go.mod kserve-kueue/go.sum kserve-kueue/
WORKDIR /go/src/github.com/kserve/kserve/kserve-kueue
RUN --mount=type=cache,target=/go/pkg/mod \
    # Retry once: the module proxy resets streams mid-download, and go sets no timeout of its own.
    timeout -v 300 go mod download || timeout -v 300 go mod download

# ---- Build stage (parallel with license on BuildKit) ----
FROM deps AS builder

ARG GOTAGS=""
WORKDIR /go/src/github.com/kserve/kserve
COPY pkg pkg
COPY kserve-kueue/cmd kserve-kueue/cmd
WORKDIR /go/src/github.com/kserve/kserve/kserve-kueue
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux GOFLAGS=-mod=readonly go build -tags "${GOTAGS}" -o kserve-kueue ./cmd

# ---- License stage (parallel with build on BuildKit) ----
FROM deps AS license

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go install github.com/google/go-licenses@v1.6.0

WORKDIR /go/src/github.com/kserve/kserve
COPY pkg pkg
COPY kserve-kueue/cmd kserve-kueue/cmd
COPY kserve-kueue/LICENSE kserve-kueue/LICENSE
COPY LICENSE LICENSE
WORKDIR /go/src/github.com/kserve/kserve/kserve-kueue
RUN --mount=type=cache,target=/go/pkg/mod \
    go-licenses save --save_path /third_party/library ./cmd

# ---- Runtime ----
FROM gcr.io/distroless/static:nonroot
COPY --from=license /third_party /third_party
COPY --from=builder /go/src/github.com/kserve/kserve/kserve-kueue/kserve-kueue /manager
ENTRYPOINT ["/manager"]

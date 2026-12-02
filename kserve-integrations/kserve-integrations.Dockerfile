# Build the kserve-integrations binary. The build context is the repository root, because the
# module requires the root module through `replace github.com/kserve/kserve => ../`.
FROM golang:1.26.8 AS deps

WORKDIR /go/src/github.com/kserve/kserve
COPY go.mod go.sum ./
COPY kserve-integrations/go.mod kserve-integrations/go.sum kserve-integrations/
WORKDIR /go/src/github.com/kserve/kserve/kserve-integrations
RUN --mount=type=cache,target=/go/pkg/mod \
    # Retry once: the module proxy resets streams mid-download, and go sets no timeout of its own.
    timeout -v 300 go mod download || timeout -v 300 go mod download

# ---- Build stage (parallel with license on BuildKit) ----
FROM deps AS builder

ARG GOTAGS=""
WORKDIR /go/src/github.com/kserve/kserve
COPY pkg pkg
COPY kserve-integrations/cmd kserve-integrations/cmd
COPY kserve-integrations/pkg kserve-integrations/pkg
WORKDIR /go/src/github.com/kserve/kserve/kserve-integrations
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux GOFLAGS=-mod=readonly go build -tags "${GOTAGS}" -o kserve-integrations ./cmd

# ---- License stage (parallel with build on BuildKit) ----
FROM deps AS license

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go install github.com/google/go-licenses@v1.6.0

WORKDIR /go/src/github.com/kserve/kserve
COPY pkg pkg
COPY kserve-integrations/cmd kserve-integrations/cmd
COPY kserve-integrations/pkg kserve-integrations/pkg
COPY kserve-integrations/LICENSE kserve-integrations/LICENSE
COPY LICENSE LICENSE
WORKDIR /go/src/github.com/kserve/kserve/kserve-integrations
RUN --mount=type=cache,target=/go/pkg/mod \
    go-licenses save --save_path /third_party/library ./cmd

# ---- Runtime ----
FROM gcr.io/distroless/static:nonroot
COPY --from=license /third_party /third_party
COPY --from=builder /go/src/github.com/kserve/kserve/kserve-integrations/kserve-integrations /manager
ENTRYPOINT ["/manager"]

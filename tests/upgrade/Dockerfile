# Build one app test executable per revision. Match Dockerfile-rocksdb's
# libraries and use the Go toolchain selected by that revision's go.mod.
ARG GO_VERSION=1.27.5
FROM golang:${GO_VERSION}-bookworm AS toolchain
FROM kava/rocksdb:v9.3.1-go1.22 AS builder

COPY --from=toolchain /usr/local/go /opt/go
ENV PATH=/opt/go/bin:${PATH} GOWORK=off GOTOOLCHAIN=local GOMAXPROCS=8 CGO_ENABLED=1
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
ARG COMMIT
RUN --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=cache,target=/go/pkg/mod \
    go test -c -mod=readonly -buildvcs=false -vet=off -tags 'netgo ledger rocksdb upgrade_replay' \
    -ldflags "-s -w -X github.com/cosmos/cosmos-sdk/version.Commit=${COMMIT}" -o /replay ./app

FROM ubuntu:22.04 AS runtime
RUN apt-get update \
    && apt-get install -y --no-install-recommends libsnappy1v5 libgflags2.2 zlib1g libbz2-1.0 \
    && rm -rf /var/lib/apt/lists/*
COPY --from=builder /usr/local/lib/ /usr/local/lib/
RUN ldconfig
COPY --from=builder /replay /usr/local/bin/replay
ENTRYPOINT ["/usr/local/bin/replay"]

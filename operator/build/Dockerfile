ARG GOLANGCI_LINT_IMAGE=golangci/golangci-lint:v2.15.0-alpine

FROM --platform=$BUILDPLATFORM ${GOLANGCI_LINT_IMAGE} AS linter

FROM --platform=$BUILDPLATFORM golang:1.27-alpine3.25@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS builder

ARG GOPROXY=https://proxy.golang.org,direct
ARG GOSUMDB=sum.golang.org

WORKDIR /workspace

COPY go.mod go.sum ./

RUN --mount=type=cache,id=gomodcache,target=/go/pkg/mod \
    --mount=type=cache,id=gobuildcache,target=/root/.cache/go-build \
    go mod download

COPY --from=linter /usr/bin/golangci-lint /go/bin/golangci-lint

COPY . .

# Check Go formatting
RUN set -e; \
    files="$(gofmt -l -s .)"; \
    if [ -n "$files" ]; then \
        echo "Go files requiring formatting:"; \
        echo "$files"; \
        exit 1; \
    fi

# Verify and test
RUN --mount=type=cache,id=gomodcache,target=/go/pkg/mod \
    --mount=type=cache,id=gobuildcache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go vet ./... && \
    CGO_ENABLED=0 go test -v ./...

RUN --mount=type=cache,id=gomodcache,target=/go/pkg/mod \
    --mount=type=cache,id=gobuildcache,target=/root/.cache/go-build \
    CGO_ENABLED=0 golangci-lint run --no-config --timeout=10m ./...

# Build
ARG TARGETOS
ARG TARGETARCH

RUN --mount=type=cache,id=gomodcache,target=/go/pkg/mod \
    --mount=type=cache,id=gobuildcache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -o ./build/_output/bin/postgres-operator \
    -gcflags all=-trimpath=${GOPATH} -asmflags all=-trimpath=${GOPATH} ./cmd/pgskipper-operator

FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

ENV OPERATOR=/usr/local/bin/postgres-operator \
    USER_UID=1001

# install operator binary
COPY --from=builder /workspace/build/_output/bin/postgres-operator ${OPERATOR}
COPY build/bin /usr/local/bin
COPY build/configs/ /opt/operator/

RUN /usr/local/bin/user_setup

ENTRYPOINT ["/usr/local/bin/postgres-operator"]

USER ${USER_UID}
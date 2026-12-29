FROM --platform=$BUILDPLATFORM golang:1.27-alpine3.25@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS builder

ARG GOPROXY=https://proxy.golang.org,direct
ARG GOSUMDB=off
ARG GOLANGCI_LINT_VERSION=2.15.0

WORKDIR /workspace

# Copy the Go Modules manifests
COPY go.mod go.mod
COPY go.sum go.sum

RUN go mod download

RUN wget -O /tmp/install-lint.sh https://golangci-lint.run/install.sh && \
    sh /tmp/install-lint.sh -b /go/bin v${GOLANGCI_LINT_VERSION} && \
    rm /tmp/install-lint.sh

COPY pkg/ pkg/
COPY cmd/ cmd/

RUN go mod tidy

# Check Go formatting
RUN set -e; \
    files="$(gofmt -l -s .)"; \
    if [ -n "$files" ]; then \
        echo "Go files requiring formatting:"; \
        echo "$files"; \
        exit 1; \
    fi

# Verify and test
RUN CGO_ENABLED=0 go vet ./... && \
    CGO_ENABLED=0 go test -v ./... && \
    CGO_ENABLED=0 golangci-lint run --no-config --timeout=10m ./...

# Build
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH CGO_ENABLED=0 go build -o ./build/_output/bin/pgskipper-replication-controller \
    -gcflags all=-trimpath=${GOPATH} -asmflags all=-trimpath=${GOPATH} ./cmd/pgskipper-replication-controller

FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

ENV CONTROLLER=/usr/local/bin/pgskipper-replication-controller \
    USER_UID=1001

COPY --from=builder /workspace/build/_output/bin/pgskipper-replication-controller ${CONTROLLER}

USER ${USER_UID}

CMD ["sh", "-c", "${CONTROLLER}"]

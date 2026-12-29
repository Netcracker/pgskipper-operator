FROM --platform=$BUILDPLATFORM golang:1.27-alpine3.25@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS builder

ARG GOPROXY=https://proxy.golang.org,direct
ARG GOSUMDB=sum.golang.org
ARG GOLANGCI_LINT_VERSION=2.15.0

WORKDIR /workspace

# Copy the Go Modules manifests
COPY go.mod go.mod
COPY go.sum go.sum

RUN go mod download

RUN wget -O /tmp/install-lint.sh https://golangci-lint.run/install.sh && \
    sh /tmp/install-lint.sh -b /go/bin v${GOLANGCI_LINT_VERSION} && \
    rm /tmp/install-lint.sh

# Copy the go source
COPY adapter/ adapter/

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
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -o /build/_output/bin/postgresql-dbaas -gcflags all=-trimpath=${GOPATH} -asmflags all=-trimpath=${GOPATH} ./adapter

FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

ENV OPERATOR=/usr/local/bin/postgresql-dbaas \
    USER_UID=1001

# install dbaas binary
COPY --from=builder build/_output/bin/postgresql-dbaas ${OPERATOR}
COPY build/bin /usr/local/bin

USER ${USER_UID}

ENTRYPOINT ["/usr/local/bin/entrypoint"]

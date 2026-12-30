FROM golang:1.27-alpine3.25@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS builder

ARG GOPROXY=https://proxy.golang.org,direct
ARG GOSUMDB=sum.golang.org
ARG GOLANGCI_LINT_VERSION=2.15.0
ARG APK_REPO=""

RUN set -eu; \
    if [ -n "$APK_REPO" ]; then \
        alpine_release="$(cat /etc/alpine-release)"; \
        apk_mirror="${APK_REPO%/}/v${alpine_release%.*}"; \
        printf '%s\n' "$apk_mirror/main" "$apk_mirror/community" > /etc/apk/repositories; \
    fi

RUN apk add --upgrade --no-cache gcc
RUN apk add --upgrade --no-cache build-base

RUN wget -O /tmp/install-lint.sh https://golangci-lint.run/install.sh && \
    sh /tmp/install-lint.sh -b /go/bin v${GOLANGCI_LINT_VERSION} && \
    rm /tmp/install-lint.sh

COPY . /workdir
WORKDIR /workdir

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
RUN CGO_ENABLED=1 go vet ./... && \
    CGO_ENABLED=1 go test -v ./... && \
    CGO_ENABLED=1 golangci-lint run --no-config --timeout=10m ./...

RUN env GOOS=$TARGETOS GOARCH=$TARGETARCH CGO_ENABLED=1 go build -o /build/_output/query-exporter \
 				-gcflags all=-trimpath=${GOPATH} -asmflags all=-trimpath=${GOPATH}

# The runtime image has no Go toolchain, module cache, or source code.
FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

ENV EXPORTER_FILE=/usr/local/bin/query-exporter \
    USER_UID=1001

COPY --from=builder /build/_output/query-exporter ${EXPORTER_FILE}

COPY build/bin /usr/local/bin


USER ${USER_UID}

ENTRYPOINT ["/usr/local/bin/entrypoint"]

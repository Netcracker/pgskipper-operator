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

# Copy the go source
COPY main/ main/
COPY pkg/ pkg/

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
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -o ./build/_output/bin/pgskipper-pgbackrest-sidecar \
    -gcflags all=-trimpath=${GOPATH} -asmflags all=-trimpath=${GOPATH} ./main/main.go

FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

ARG APK_REPO=""

ENV USER=postgres \
    HOME=/home/pg

COPY build/build-pgbackrest.sh /tmp/build-pgbackrest.sh

RUN set -eu; \
    if [ -n "$APK_REPO" ]; then \
        alpine_release="$(cat /etc/alpine-release)"; \
        apk_mirror="${APK_REPO%/}/v${alpine_release%.*}"; \
        printf '%s\n' "$apk_mirror/main" "$apk_mirror/community" > /etc/apk/repositories; \
    fi

# Install build dependencies and runtime dependencies
RUN apk add --update --no-cache \
    # Runtime dependencies
    busybox \
    ssl_client \
    curl \
    openssh \
    # Runtime libraries for pgbackrest
    openssl \
    libxml2 \
    zlib \
    bzip2 \
    lz4 \
    zstd \
    postgresql-client \
    yaml \
    # Build dependencies for pgbackrest
    build-base \
    meson \
    ninja \
    autoconf \
    automake \
    libtool \
    pkgconfig \
    openssl-dev \
    libxml2-dev \
    zlib-dev \
    bzip2-dev \
    lz4-dev \
    zstd-dev \
    postgresql-dev \
    yaml-dev \
    wget \
    tar && \
    chmod +x /tmp/build-pgbackrest.sh && \
    sh /tmp/build-pgbackrest.sh && \
    rm /tmp/build-pgbackrest.sh && \
    # Remove build dependencies to reduce image size
    apk del \
    build-base \
    meson \
    ninja \
    autoconf \
    automake \
    libtool \
    pkgconfig \
    openssl-dev \
    postgresql-dev \
    yaml-dev \
    wget \
    tar

COPY --from=builder /workspace/build/_output/bin/pgskipper-pgbackrest-sidecar /usr/local/bin/pgskipper-pgbackrest-sidecar
COPY build/start.sh /opt/start.sh

RUN mkdir ${HOME}

RUN chgrp 0 /etc &&  \
    chmod g+w /etc && \
    chgrp 0 /etc/passwd &&  \
    chmod g+w /etc/passwd && \
    chmod 777 ${HOME} && \
    chmod 770 /var/lib/pgbackrest && \
    chmod 770 /var/log/pgbackrest && \
    chmod 770 /var/spool/pgbackrest && \
    chown postgres:0 /var/lib/pgbackrest && \
    chown postgres:0 /var/log/pgbackrest && \
    chown postgres:0 /var/spool/pgbackrest && \
    chmod 777 /opt/start.sh &&  \
    chmod +x /opt/start.sh

VOLUME /etc

CMD ["sh", "/opt/start.sh"]
USER ${USER}

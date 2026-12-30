# checkov:skip=CKV_DOCKER_3: Backward compatibility
ARG GOLANGCI_LINT_IMAGE=golangci/golangci-lint:v2.15.0-alpine

FROM --platform=$BUILDPLATFORM ${GOLANGCI_LINT_IMAGE} AS linter

FROM --platform=$BUILDPLATFORM golang:1.27-alpine3.25@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS builder

ARG GOPROXY=https://proxy.golang.org,direct
ARG GOSUMDB=sum.golang.org

COPY --from=linter /usr/bin/golangci-lint /go/bin/golangci-lint

ENV GO111MODULE=on

# Copy the go source
COPY go /workspace

WORKDIR /workspace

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
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -o ./_output/bin/azure_restore ./cmd/main.go

FROM python:3.12.3-slim AS python-lint

ARG PIP_INDEX_URL=https://pypi.org/simple

WORKDIR /workspace

RUN pip install --no-cache-dir \
    flake8==7.5.0 \
    mccabe==0.7.0 \
    pycodestyle==2.15.0 \
    pyflakes==4.1.0

COPY . .

RUN python -m flake8 --max-line-length=120 .

FROM ubuntu:22.04@sha256:f8094bc50f643efc04935a4bc01e4050c7e117cfaefc6653c8215aa876f7762f

ARG APT_REPO=""
ARG APT_SECURITY_REPO=""
ARG PGDG_REPO=http://apt.postgresql.org/pub/repos/apt
ARG PIP_INDEX_URL=https://pypi.org/simple

ENV PG_CLUSTER_NAME=common STORAGE_ROOT=/backup-storage EXTERNAL_STORAGE_ROOT=/external \
    LC_ALL=en_US.UTF-8 \
    LANG=en_US.UTF-8

COPY docker/pip.conf /root/.pip/pip.conf

RUN set -eu; \
    for repo in "$APT_REPO" "$APT_SECURITY_REPO"; do \
        case "$repo" in \
            ""|http://*) ;; \
            *) echo "APT mirrors must use HTTP"; exit 1 ;; \
        esac; \
    done

RUN set -eu; \
    if [ -n "$APT_REPO" ]; then \
        sed -i \
            -e "s|http://archive.ubuntu.com/ubuntu|${APT_REPO%/}|g" \
            -e "s|http://ports.ubuntu.com/ubuntu-ports|${APT_REPO%/}|g" \
            /etc/apt/sources.list; \
    fi; \
    security_repo="${APT_SECURITY_REPO:-$APT_REPO}"; \
    if [ -n "$security_repo" ]; then \
        sed -i "s|http://security.ubuntu.com/ubuntu|${security_repo%/}|g" \
            /etc/apt/sources.list; \
    fi

RUN echo "deb [trusted=yes] ${PGDG_REPO} jammy-pgdg main" \
    >> /etc/apt/sources.list.d/pgdg.list
RUN cat /etc/apt/sources.list
RUN ls -la /etc/apt/
RUN apt-get -y update
RUN apt-get -o DPkg::Options::="--force-confnew" -y dist-upgrade
RUN apt-get update && \
    apt-get install -y --allow-downgrades gcc-12 cpp-12 gcc-12-base libgcc-12-dev libstdc++6 libgcc-s1 libnsl2
RUN apt-get --no-install-recommends install -y python3.11 python3.11-dev python3-pip libpq-dev cython3 \
    && update-alternatives --install /usr/bin/python3 python3 /usr/bin/python3.11 1

RUN ls -ls /usr/bin/
ARG DEBIAN_FRONTEND=noninteractive
RUN apt-get --no-install-recommends install -y comerr-dev \
                       unzip \
                       build-essential \
                       manpages-dev \
                       libkrb5-dev \
                       libsasl2-dev libldap2-dev libssl-dev \
                       postgresql-13 postgresql-14 postgresql-15 postgresql-16 postgresql-17 postgresql-18 postgresql-19 \
                       jq \
                       openssl curl \
                       awscli \
                       vim \
                       locales
RUN python3 -m pip install -U setuptools==82.0.1 wheel==0.47.0

COPY docker/requirements.txt /root/requirements.txt
RUN python3 -m pip install -U setuptools==82.0.1 wheel==0.47.0 && \
    python3 -m pip install --upgrade pip && \
    python3 -m pip install --no-cache-dir -r /root/requirements.txt && \
    python3 -m pip uninstall -y jaraco.context setuptools wheel && \
    rm -rf /usr/local/lib/python3.*/dist-packages/setuptools* \
           /usr/local/lib/python3.*/dist-packages/wheel* \
           /usr/local/lib/python3.*/dist-packages/jaraco* \
           /usr/lib/python3.*/dist-packages/setuptools* \
           /usr/lib/python3.*/dist-packages/wheel* && \
    apt-get remove -y --purge gcc-12 python3-dev libpq-dev cython3 && \
    apt-get autoremove -y && \
    locale-gen en_US.UTF-8 && \
    apt-get clean

RUN ln -s /usr/bin/python3 /usr/bin/python

COPY --from=builder /workspace/_output/bin/azure_restore /opt/backup/
COPY --from=python-lint /workspace/docker/postgres/ \
    /workspace/docker/health.sh /opt/backup/
COPY docker/granular /opt/backup/granular
COPY docker/postgres/encryption.py /opt/backup/granular/encryption.py
COPY docker/external_scripts/azure_restore.sh /opt/backup/
COPY maintenance /maintenance

RUN mkdir -p /backup-storage/ && \
    mkdir -p /external/ && \
    chmod -R +x /opt/backup/ && \
    chmod -R 777 /opt/backup/ && \
    chmod -R 777 /backup-storage/ && \
    chmod -R 777 /external/ && \
    chmod -R g+w /maintenance/recovery/ && \
    chmod +x /maintenance/recovery/*.sh && \
    chgrp -R 0 /backup-storage/ && \
    chgrp -R 0 /external/ && \
    chmod g+w /etc && \
    chgrp 0 /etc/passwd &&  \
    chmod g+w /etc/passwd


#VOLUME /backup-storage
#VOLUME /external
# Volumes are defined to support read-only root file system
VOLUME /etc
VOLUME /opt/backup
VOLUME /tmp

EXPOSE 8080 8081 8082 9000

CMD ["bash", "/opt/backup/start_backup_daemon.sh"]

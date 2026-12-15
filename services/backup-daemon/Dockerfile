# checkov:skip=CKV_DOCKER_3: Backward compatibility
# Package mirror overrides for internal builds. `docker build .` without arguments is unchanged.
# GOSUMDB=off disables Go checksum database verification.
#   docker build --build-arg APT_REPO=https://mirror.example.com/ubuntu \
#                --build-arg GOPROXY=https://mirror.example.com/api/go \
#                --build-arg GOSUMDB=off \
#                --build-arg PIP_INDEX_URL=https://mirror.example.com/api/pypi/group/simple .
FROM --platform=$BUILDPLATFORM golang:1.27-alpine3.25@sha256:116c17d8c68fa18fe4d06e6701246279c4640780f2b45d91282fa33b3bc8e3b1 AS builder
ARG GOPROXY=https://proxy.golang.org,direct
ARG GOSUMDB=sum.golang.org

ENV GO111MODULE=on

# Copy the go source
COPY go /workspace

WORKDIR /workspace

RUN go mod tidy

# Build
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -o ./_output/bin/azure_restore ./cmd/main.go

FROM ubuntu:22.04@sha256:b000e69a50ff940390233025e7a337fb8469b509e2334fa4d018ac30f3e18cdb
ARG APT_REPO=""
ARG PIP_INDEX_URL=https://pypi.org/simple

ENV PG_CLUSTER_NAME=common STORAGE_ROOT=/backup-storage EXTERNAL_STORAGE_ROOT=/external \
    LC_ALL=en_US.UTF-8 \
    LANG=en_US.UTF-8

COPY docker/pip.conf /root/.pip/pip.conf

RUN echo "deb [trusted=yes] http://apt.postgresql.org/pub/repos/apt jammy-pgdg main" >> /etc/apt/sources.list.d/pgdg.list
RUN cat /etc/apt/sources.list
RUN ls -la /etc/apt/
RUN set -eu; \
    if [ -n "$APT_REPO" ]; then \
      sed -i -E "s#https?://[A-Za-z0-9.-]*(archive|security)\.ubuntu\.com/ubuntu/?#${APT_REPO%/}/#g" \
        /etc/apt/sources.list $(ls /etc/apt/sources.list.d/*.sources 2>/dev/null || true); \
    fi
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
COPY docker/postgres/ docker/health.sh /opt/backup/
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

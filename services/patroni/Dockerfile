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
ARG PGDG_REPO=https://apt.postgresql.org/pub/repos/apt
ARG PGDG_KEY_URL=https://www.postgresql.org/media/keys/ACCC4CF8.asc
ARG PIP_INDEX_URL=https://pypi.org/simple

ARG PIGSTY_REPO=https://repo.pigsty.io/apt/pgsql/jammy
ARG PIGSTY_KEY_URL=https://repo.pigsty.io/key
ARG PIGSTY_PIN_ORIGIN=repo.pigsty.io

USER root

ARG PG_VERSION=15  # Default to 15 if not provided

ENV POD_IDENTITY="node1" \
    PATRONI_TTL=45 \
    PATRONI_LOOP_WAIT=20 \
    PATRONI_RETRY_TIMEOUT=10 \
    PATRONI_MAXIMUM_LAG_ON_FAILOVER=1048576 \
    PATRONI_SYNCHRONOUS_MODE="false" \
    PG_CLUST_NAME="common" \
    PG_MAX_CONNECTIONS=200 \
    PG_CONF_MAX_PREPARED_TRANSACTIONS=200 \
    PATRONICTL_CONFIG_FILE="/patroni/pg_node.yml" \
    PG_BIN_DIR="/usr/lib/postgresql/$PG_VERSION/bin/" \
    POSTGRESQL_VERSION=$PG_VERSION \
    LC_ALL=en_US.UTF-8 \
    LANG=en_US.UTF-8 \
    EDITOR=/usr/bin/vi \
    PATH="/usr/lib/postgresql/$PG_VERSION/bin/:${PATH}"

# Official CentOS repos contain libprotobuf-c 1.0.2, but decoderbufs require 1.1+, thus,
# we craft a custom build of protobuf-c and publish it at this repo.
# Remove this line after moving to the next CentOS releases.
COPY scripts/archive_wal.sh /opt/scripts/archive_wal.sh
COPY ./scripts/pip.conf /root/.pip/pip.conf
COPY ./scripts/postgresql.conf /tmp/postgresql.conf
COPY ./scripts/fix_permission.sh /usr/libexec/fix-permissions
COPY --from=python-lint /workspace/scripts/* /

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

RUN apt-get update && \
    apt-get install -y --no-install-recommends ca-certificates curl gnupg && \
    mkdir -p /etc/apt/keyrings && \
    curl -fsSL ${PGDG_KEY_URL} \
        -o /etc/apt/keyrings/pgdg.asc && \
    pgdg_fingerprint=$(gpg --show-keys --with-colons /etc/apt/keyrings/pgdg.asc | awk -F: '$1 == "fpr" {print $10; exit}') && \
    test "$pgdg_fingerprint" = "B97B0AFCAA1A47F044F244A07FCC7D46ACCC4CF8" && \
    echo "deb [signed-by=/etc/apt/keyrings/pgdg.asc] ${PGDG_REPO} jammy-pgdg main" \
    > /etc/apt/sources.list.d/pgdg.list && \
    if [ "$PG_VERSION" -ge 19 ]; then \
        curl -fsSL ${PIGSTY_KEY_URL} -o /tmp/pigsty.asc && \
        fingerprint=$(gpg --show-keys --with-colons /tmp/pigsty.asc | awk -F: '$1 == "fpr" {print $10; exit}') && \
        test "$fingerprint" = "9592A7BC7A682E7333376E09E7935D8DB9BD8B20" && \
        gpg --batch --dearmor -o /etc/apt/keyrings/pigsty.gpg /tmp/pigsty.asc && \
        chmod 0644 /etc/apt/keyrings/pigsty.gpg && \
        echo "deb [signed-by=/etc/apt/keyrings/pigsty.gpg] ${PIGSTY_REPO} jammy main" \
        > /etc/apt/sources.list.d/pigsty.list && \
        printf '%s\n' \
        'Package: *' \
        "Pin: origin ${PIGSTY_PIN_ORIGIN}" \
        'Pin-Priority: 100' \
        '' \
        'Package: postgresql-19-pgnodemx postgresql-19-decoderbufs' \
        "Pin: origin ${PIGSTY_PIN_ORIGIN}" \
        'Pin-Priority: 500' \
        > /etc/apt/preferences.d/pigsty && \
        rm -f /tmp/pigsty.asc; \
    fi

RUN ls -la /etc/apt/

RUN apt-get -y update && \
    apt-get -o DPkg::Options::="--force-confnew" -y upgrade && \
    rm -rf /var/lib/apt/lists/*
RUN apt-get update && \
    apt-get install -y --allow-downgrades gcc-12 cpp-12 gcc-12-base libgcc-12-dev libstdc++6 libgcc-s1 libnsl2
RUN apt-get --no-install-recommends install -y python3.11 python3-pip python3-dev libpq-dev cython3 wget curl

# rename 'tape' group to 'postgres' and creating postgres user - hask for ubuntu
RUN groupmod -n postgres tape
RUN adduser -uid 26 -gid 26 postgres

# Install pgBackRest from source
ENV PGBACKREST_VERSION="2.60.1"
RUN apt-get --no-install-recommends install -y \
    build-essential \
    libssl-dev \
    libxml2-dev \
    libpq-dev \
    liblz4-dev \
    libzstd-dev \
    libbz2-dev \
    libyaml-dev \
    meson \
    ninja-build \
    pkg-config && \
    cd /tmp && \
    wget https://github.com/pgbackrest/pgbackrest/releases/download/release/${PGBACKREST_VERSION}/pgbackrest-${PGBACKREST_VERSION}.tar.gz && \
    tar -xzf pgbackrest-${PGBACKREST_VERSION}.tar.gz && \
    cd pgbackrest-${PGBACKREST_VERSION} && \
    meson setup build && \
    ninja -C build && \
    ninja -C build install && \
    cd / && \
    rm -rf /tmp/pgbackrest-${PGBACKREST_VERSION} /tmp/pgbackrest-${PGBACKREST_VERSION}.tar.gz && \
    apt-get purge -y --auto-remove \
    build-essential \
    libssl-dev \
    libxml2-dev \
    libpq-dev \
    liblz4-dev \
    libzstd-dev \
    libbz2-dev \
    libyaml-dev \
    meson \
    ninja-build \
    pkg-config && \
    apt-get clean && \
    mkdir -p /var/lib/pgbackrest && \
    mkdir -p /var/log/pgbackrest && \
    mkdir -p /var/spool/pgbackrest

ARG DEBIAN_FRONTEND=noninteractive

RUN apt-get update && \
    apt-get --no-install-recommends install -y postgresql-$PG_VERSION postgresql-contrib-$PG_VERSION postgresql-server-dev-$PG_VERSION postgresql-plpython3-$PG_VERSION postgresql-$PG_VERSION-hypopg postgresql-$PG_VERSION-powa postgresql-$PG_VERSION-orafce\
    hostname gettext jq vim \
    postgresql-$PG_VERSION-cron postgresql-$PG_VERSION-repack postgresql-$PG_VERSION-pgaudit postgresql-$PG_VERSION-pg-stat-kcache postgresql-$PG_VERSION-pg-qualstats postgresql-$PG_VERSION-set-user postgresql-$PG_VERSION-postgis \
    postgresql-$PG_VERSION-pg-wait-sampling postgresql-$PG_VERSION-pg-track-settings postgresql-$PG_VERSION-pg-hint-plan postgresql-$PG_VERSION-pgnodemx postgresql-$PG_VERSION-decoderbufs postgresql-$PG_VERSION-pglogical postgresql-$PG_VERSION-pgvector \
    postgresql-$PG_VERSION-pg-failover-slots

# Install LDAP utilities including openldap-clients and necessary libraries
RUN apt-get update && apt-get install -y \
    ldap-utils \
    libldap-2.5-0 \
    libsasl2-modules-gssapi-mit \
    libldap-common \
    && rm -rf /var/lib/apt/lists/*


RUN localedef -i en_US -f UTF-8 en_US.UTF-8 && \
    localedef -i es_PE -f UTF-8 es_PE.UTF-8 && \
    localedef -i es_ES -f UTF-8 es_ES.UTF-8

RUN wget https://github.com/zubkov-andrei/pg_profile/releases/download/4.16/pg_profile--4.16.tar.gz && \
    tar -xzf pg_profile--4.16.tar.gz --directory $(pg_config --sharedir)/extension && \
    rm -rf pg_profile--4.16.tar.gz

RUN set -eux; \
    apt-get update; \
    apt-get install -y postgresql-$PG_VERSION-pgsentinel; \
    if [ "$PG_VERSION" -gt 18 ]; then \
        echo "Skipping pg_dbms_stats: not supported on PostgreSQL $PG_VERSION"; \
    else \
        apt-get install -y git make gcc; \
        if [ "$PG_VERSION" -eq 18 ]; then \
            git clone https://github.com/Tvion/pg_dbms_stats.git && \
            cd pg_dbms_stats && \
            git checkout cd1886af0f8b22acb39196da4b3dc6dcc885f199; \
        else \
            git clone --depth 1 --branch REL14_0 https://github.com/ossc-db/pg_dbms_stats.git; \
            cd pg_dbms_stats && sed -i 's/$(MAJORVERSION)/14/g' Makefile; \
        fi; \
        make install; \
        cd /; \
        apt-get purge -y --auto-remove git make gcc; \
        rm -rf pg_dbms_stats; \
    fi; \
    rm -rf /var/lib/apt/lists/*

# Install credcheck extension
RUN apt-get update && \
    apt-get install -y postgresql-${PG_VERSION}-credcheck && \
    rm -rf /var/lib/apt/lists/*

RUN apt-get update && \
    apt-get install -y alien vmtouch openssh-server && \
    rm -rf /var/lib/apt/lists/*

RUN cat /root/.pip/pip.conf
# 1. Install pip dependencies
# 2. Uninstall pip-managed setuptools, wheel, and jaraco
# 3. Surgically delete system-managed setuptools and wheel folders (leaves pip intact)
COPY requirements.txt /root/requirements.txt
RUN python3 -m pip install -U setuptools==82.0.1 wheel==0.47.0 && \
    python3 -m pip install --no-cache-dir -r /root/requirements.txt && \
    python3 -m pip uninstall -y jaraco.context setuptools wheel && \
    rm -rf /usr/local/lib/python3.10/dist-packages/setuptools* \
           /usr/local/lib/python3.10/dist-packages/wheel* \
           /usr/local/lib/python3.10/dist-packages/jaraco* \
           /usr/lib/python3/dist-packages/setuptools* \
           /usr/lib/python3/dist-packages/wheel*

# Explicitly install patched libaom3 version
RUN apt-get update && \
    (apt-get --no-install-recommends install -y libaom3=3.3.0-1ubuntu0.1 || \
     apt-get --no-install-recommends install -y libaom3) && \
    rm -rf /var/lib/apt/lists/*


RUN mv /var/lib/postgresql /var/lib/pgsql

RUN sed -i "s/postgres:!/postgres:*/" /etc/shadow && \
    sed -i "s/#PubkeyAuthentication yes/PubkeyAuthentication yes/" /etc/ssh/sshd_config && \
    sed -i "s/#PasswordAuthentication yes/PasswordAuthentication no/" /etc/ssh/sshd_config && \
    sed -i 's/#Port.*$/Port 3022/' /etc/ssh/sshd_config && \
    sed -i "s/#PermitUserEnvironment no/PermitUserEnvironment yes/" /etc/ssh/sshd_config && \
    sed -i "s/UsePAM yes/UsePAM no/" /etc/ssh/sshd_config && \
    sed -i "s@#HostKey /etc/ssh/ssh_host_rsa_key@HostKey ~/.ssh/id_rsa@" /etc/ssh/sshd_config

RUN chgrp 0 /etc &&  \
    chmod g+w /etc && \
    chgrp 0 /etc/passwd &&  \
    chmod g+w /etc/passwd && \
    chmod g+w /home && \
    mkdir /patroni && chmod -R 777 /patroni/ && \
    chmod +x /usr/libexec/fix-permissions && \
    /usr/libexec/fix-permissions /var/run/postgresql && \
    /usr/libexec/fix-permissions /var/lib/pgsql && \
    mkdir -p /var/lib/pgsql/data/ && \
    chown -R postgres:postgres /var/lib/pgsql && \
    chmod +x /*.py && \
    chmod +x /*.sh && \
    chmod 777 /opt/scripts/archive_wal.sh && \
    ln -s /usr/bin/python3 /usr/bin/python

RUN chmod 777 /var/lib/pgbackrest && \
    chmod 777 /var/log/pgbackrest && \
    chmod 777 /var/spool/pgbackrest && \
    chown postgres:0 /var/lib/pgbackrest && \
    chown postgres:0 /var/log/pgbackrest && \
    chown postgres:0 /var/spool/pgbackrest

# Volumes are defined to support read-only root file system
VOLUME /etc
VOLUME /patroni
VOLUME /run/postgresql

WORKDIR /patroni
ENTRYPOINT ["/start.sh"]

USER 26
EXPOSE 5432
EXPOSE 8008

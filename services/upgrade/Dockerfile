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

ENV LC_ALL=en_US.UTF-8 \
    LANG=en_US.UTF-8
ARG DEBIAN_FRONTEND=noninteractive

RUN echo start
RUN mkdir -p /var/lib/pgsql/data/ && mkdir -p /var/lib/pgsql/tmp_data/

# fix for non-ha
RUN mkdir /properties && touch /properties/empty-conf.conf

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

# Install prerequisites for repository GPG validation
RUN apt-get update && \
    apt-get install -y --no-install-recommends ca-certificates curl gnupg

# Configure PostgreSQL repositories
RUN mkdir -p /etc/apt/keyrings && \
    curl -fsSL "${PGDG_KEY_URL}" \
        -o /etc/apt/keyrings/pgdg.asc && \
    pgdg_fingerprint=$(gpg --show-keys --with-colons /etc/apt/keyrings/pgdg.asc | awk -F: '$1 == "fpr" {print $10; exit}') && \
    test "$pgdg_fingerprint" = "B97B0AFCAA1A47F044F244A07FCC7D46ACCC4CF8" && \
    chmod 0644 /etc/apt/keyrings/pgdg.asc && \
    echo "deb [signed-by=/etc/apt/keyrings/pgdg.asc] ${PGDG_REPO} jammy-pgdg main" \
    > /etc/apt/sources.list.d/pgdg.list && \
    curl -fsSL "${PIGSTY_KEY_URL}" -o /tmp/pigsty.asc && \
    pigsty_fingerprint=$(gpg --show-keys --with-colons /tmp/pigsty.asc | awk -F: '$1 == "fpr" {print $10; exit}') && \
    test "$pigsty_fingerprint" = "9592A7BC7A682E7333376E09E7935D8DB9BD8B20" && \
    gpg --batch --dearmor \
        -o /etc/apt/keyrings/pigsty.gpg \
        /tmp/pigsty.asc && \
    chmod 0644 /etc/apt/keyrings/pigsty.gpg && \
    rm -f /tmp/pigsty.asc && \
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
    > /etc/apt/preferences.d/pigsty
RUN ls -la /etc/apt/
RUN apt-get -y update
RUN apt-get -o DPkg::Options::="--force-confnew" -y dist-upgrade

RUN groupmod -n postgres tape
RUN adduser -uid 26 -gid 26 postgres

# Install like base image
RUN apt-get --no-install-recommends install -y gcc-12 python3.11 python3-pip python3-dev wget

RUN python3 -m pip install --no-cache-dir --upgrade wheel==0.47.0 setuptools==82.0.1 && \
    python3 -m pip uninstall -y jaraco.context setuptools wheel && \
    rm -rf /usr/local/lib/python3.*/dist-packages/setuptools* \
           /usr/local/lib/python3.*/dist-packages/wheel* \
           /usr/local/lib/python3.*/dist-packages/jaraco* \
           /usr/lib/python3.*/dist-packages/setuptools* \
           /usr/lib/python3.*/dist-packages/wheel*

# Explicitly install patched libaom3 version
RUN apt-get --no-install-recommends install -y libaom3=3.3.0-1ubuntu0.1 || apt-get --no-install-recommends install -y libaom3

RUN apt-get -y update
RUN apt-get -o DPkg::Options::="--force-confnew" -y dist-upgrade
RUN apt-get --no-install-recommends install -y \
     postgresql-12 postgresql-server-dev-12 \
     postgresql-13 postgresql-server-dev-13 \
     postgresql-14 postgresql-server-dev-14 \
     postgresql-15 postgresql-server-dev-15 \
     postgresql-16 postgresql-server-dev-16 \
     postgresql-17 postgresql-server-dev-17 \
     postgresql-18 postgresql-server-dev-18 \
     postgresql-19 postgresql-server-dev-19 \
     postgresql-12-pg-track-settings postgresql-12-pg-wait-sampling postgresql-12-cron postgresql-12-set-user postgresql-12-pg-stat-kcache postgresql-12-pgaudit postgresql-12-pg-qualstats postgresql-12-hypopg postgresql-12-powa \
     postgresql-13-pg-track-settings postgresql-13-pg-wait-sampling postgresql-13-cron postgresql-13-set-user postgresql-13-pg-stat-kcache postgresql-13-pgaudit postgresql-13-pg-qualstats postgresql-13-hypopg postgresql-13-powa \
     postgresql-14-pg-track-settings postgresql-14-pg-wait-sampling postgresql-14-cron postgresql-14-set-user postgresql-14-postgis postgresql-14-pg-stat-kcache postgresql-14-pgaudit postgresql-14-pg-qualstats postgresql-14-hypopg postgresql-14-powa postgresql-14-pg-hint-plan postgresql-14-pgnodemx postgresql-14-decoderbufs \
     postgresql-15-pg-track-settings postgresql-15-pg-wait-sampling postgresql-15-cron postgresql-15-set-user postgresql-15-postgis postgresql-15-pg-stat-kcache postgresql-15-pgaudit postgresql-15-pg-qualstats postgresql-15-hypopg postgresql-15-powa postgresql-15-pg-hint-plan postgresql-15-pgnodemx postgresql-15-decoderbufs postgresql-15-pgsentinel postgresql-15-pglogical postgresql-15-pgvector postgresql-15-pg-failover-slots \
     postgresql-16-pg-track-settings postgresql-16-pg-wait-sampling postgresql-16-cron postgresql-16-set-user postgresql-16-postgis postgresql-16-pg-stat-kcache postgresql-16-pgaudit postgresql-16-pg-qualstats postgresql-16-hypopg postgresql-16-powa postgresql-16-pg-hint-plan postgresql-16-pgnodemx postgresql-16-decoderbufs postgresql-16-pgsentinel postgresql-16-pglogical postgresql-16-pgvector postgresql-16-pg-failover-slots \
     postgresql-17-pg-track-settings postgresql-17-pg-wait-sampling postgresql-17-cron postgresql-17-set-user postgresql-17-postgis postgresql-17-pg-stat-kcache postgresql-17-pgaudit postgresql-17-pg-qualstats postgresql-17-hypopg postgresql-17-powa postgresql-17-pg-hint-plan postgresql-17-pgnodemx postgresql-17-decoderbufs postgresql-17-pgsentinel postgresql-17-pglogical postgresql-17-pgvector postgresql-17-pg-failover-slots \
     postgresql-18-pg-track-settings postgresql-18-pg-wait-sampling postgresql-18-cron postgresql-18-set-user postgresql-18-postgis postgresql-18-pg-stat-kcache postgresql-18-pgaudit postgresql-18-pg-qualstats postgresql-18-hypopg postgresql-18-powa postgresql-18-pg-hint-plan postgresql-18-pgnodemx postgresql-18-decoderbufs postgresql-18-pgsentinel postgresql-18-pglogical postgresql-18-pgvector postgresql-18-pg-failover-slots \
     postgresql-19-pg-track-settings postgresql-19-pg-wait-sampling postgresql-19-cron postgresql-19-set-user postgresql-19-postgis postgresql-19-pg-stat-kcache postgresql-19-pgaudit postgresql-19-pg-qualstats postgresql-19-hypopg postgresql-19-powa postgresql-19-pg-hint-plan postgresql-19-pgnodemx postgresql-19-decoderbufs postgresql-19-pgsentinel postgresql-19-pglogical postgresql-19-pgvector postgresql-19-pg-failover-slots 
RUN apt-get --no-install-recommends install -y libproj-dev libgdal30 libgeos3.10.2 libgeotiff5 libsfcgal1

RUN set -eux; \
    apt-get update && apt-get install -y git make gcc; \
    git clone --depth 1 --branch REL14_0 https://github.com/ossc-db/pg_dbms_stats.git /tmp/pg_dbms_stats; \
    sed -i 's/$(MAJORVERSION)/14/g' /tmp/pg_dbms_stats/Makefile; \
    for ver in 14 15 16 17; do \
        make -C /tmp/pg_dbms_stats clean || true; \
        make -C /tmp/pg_dbms_stats PG_CONFIG=/usr/lib/postgresql/${ver}/bin/pg_config install; \
    done; \
    rm -rf /tmp/pg_dbms_stats; \
    git clone https://github.com/Tvion/pg_dbms_stats.git /tmp/pg_dbms_stats; \
    git -C /tmp/pg_dbms_stats checkout cd1886af0f8b22acb39196da4b3dc6dcc885f199; \
    make -C /tmp/pg_dbms_stats PG_CONFIG=/usr/lib/postgresql/18/bin/pg_config install; \
    rm -rf /tmp/pg_dbms_stats; \
    apt-get purge -y --auto-remove git make gcc

RUN localedef -i en_US -f UTF-8 en_US.UTF-8 && \
    localedef -i es_PE -f UTF-8 es_PE.UTF-8 && \
    localedef -i es_ES -f UTF-8 es_ES.UTF-8
# Migrate .rpm to .deb
RUN apt-get install -y alien

RUN apt-get install -y protobuf-compiler

WORKDIR /tmp

COPY ./docker/start.sh /start.sh

RUN chgrp 0 /etc &&  \
    chmod g+w /etc && \
    chgrp 0 /etc/passwd &&  \
    chmod g+w /etc/passwd

RUN chgrp 0 /var/lib/pgsql/ && chmod g+w /var/lib/pgsql/ && chmod 777 /var/lib/pgsql && \
    chgrp 0 /var/run/postgresql/ && chmod g+w /var/run/postgresql/ && chmod 777 /var/run/postgresql && \
    chmod -R 777 /etc/passwd && \
    mv /usr/bin/python3.11 /usr/bin/python && ln -fs /usr/bin/python /usr/bin/python3 && \
    chmod +x /start.sh


RUN pg_config --version | grep -o "[0-9]*" | head -n 1
VOLUME /var/lib/pgsql
VOLUME /var/run/postgresql

CMD ["/bin/bash", "/start.sh"]

USER 26

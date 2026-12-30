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

FROM ghcr.io/netcracker/qubership-docker-integration-tests:0.6.5@sha256:7f4070248d6b76d647dbf07b99a23d17c53786526ca85182d5627c2a0aa50d3e

ARG APK_REPO=""

ENV LC_ALL=en_US.UTF-8 \
    LANG=en_US.UTF-8

USER root

RUN set -eu; \
    if [ -n "$APK_REPO" ]; then \
        alpine_release="$(cat /etc/alpine-release)"; \
        apk_mirror="${APK_REPO%/}/v${alpine_release%.*}"; \
        printf '%s\n' "$apk_mirror/main" "$apk_mirror/community" > /etc/apk/repositories; \
    fi

COPY docker/pip.conf /root/.pip/pip.conf
COPY docker/requirements.txt /root/requirements.txt

RUN set -x \
    && apk add --update --no-cache build-base \
    && pip3 install --no-cache-dir -r /root/requirements.txt \
    && pip3 uninstall -y pip

RUN chmod -R g=u /etc/passwd && \
    mkdir /app && \
    mkdir /test_runs

COPY --from=python-lint /workspace/app/* /app/
COPY robot /test_runs/
COPY robot ${ROBOT_HOME}/tests
COPY docker/uid_entrypoint /opt/uid_entrypoint
COPY docker/robot-entrypoint.sh /opt/robot-entrypoint.sh

RUN chgrp -R 0 /app && chmod g+w /app && \
    chgrp -R 0 /test_runs && chmod -R g+w /test_runs && \
    chmod +x /opt/uid_entrypoint /opt/robot-entrypoint.sh && \
    chown -R 1000:0 "${ROBOT_HOME}" && chmod -R 775 "${ROBOT_HOME}"

# Volumes are defined to support read-only root file system
VOLUME /etc
VOLUME /app
VOLUME /test_runs
VOLUME /tmp

USER 1001
WORKDIR /app

ENTRYPOINT [ "/opt/uid_entrypoint" ]
CMD ["/opt/robot-entrypoint.sh", "run-robot-without-ttyd"]

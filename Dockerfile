# Compile on the build host and cross-compile to the target: an emulated Go
# build is many times slower.
FROM --platform=$BUILDPLATFORM golang:1.26.12-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG TARGETOS TARGETARCH COMMIT=docker BUILD_DATE=container
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w -X github.com/cyberducttape/StePanel.Commit=$COMMIT -X github.com/cyberducttape/StePanel.BuildDate=$BUILD_DATE" -o /out/stepanel ./cmd/stepanel
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/stepanelctl ./cmd/stepanelctl

FROM debian:bookworm-slim@sha256:88200866dfff7ea7f5cbcb6ec7c8a701889efe6fe859fe64d6990e4b07ea4171

# REPRODUCIBILITY: The base image digest is fixed, but apt-get still resolves
# unpinned runtime packages from the live Debian Bookworm repositories. This
# provides a reviewable package inventory, not byte-for-byte reproducibility.
# Use a dated Debian snapshot or a complete external package lock when
# reproducible image contents are required.
#
# docker/apt-pins.txt records the runtime package inventory; it is not a
# complete package lock.
# Never use apt-get upgrade, which pulls untested/unreviewed versions.
# Track version updates in git with CVE or improvement justification.
# CVE-2026-109518 (HIGH): the base image's apt 2.6.1 is fixed in 2.6.2, so
# exactly apt and libapt-pkg6.0 are upgraded (not apt-get upgrade).
# CVE-2025-6020 (HIGH, linux-pam directory traversal): the base image's PAM
# 1.5.2-6+deb12u2 is fixed in 1.5.2-6+deb12u3, so exactly the four PAM
# packages are upgraded the same way.
# CVE-2026-124851 (HIGH, zstd information disclosure): upgrade the base image's
# vulnerable libzstd1 package to the fixed Bookworm security update.
# CVE-2026-85091 (HIGH, zlib heap buffer overflow): upgrade zlib1g to its fixed
# Bookworm security update as well.
# CVE-2026-53613 (HIGH, util-linux mount TOCTOU): the base image's util-linux
# 2.38.1-5+deb12u3 is fixed in 2.38.1-5+deb12u4, so exactly the util-linux
# binary packages present in the image are upgraded.
# CVE-2026-136270 (HIGH, glibc OUTPUT_CHARSET not sanitized): the base image's
# glibc 2.36-9+deb12u14 is fixed in 2.36-9+deb12u15; upgrade libc6 and
# libc-bin together so the loader and runtime stay at one version.
# CVE-2026-150246 (HIGH, shadow-utils prefix symlink race): the base image's
# login/passwd packages are upgraded together to the fixed Bookworm version.
RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        ca-certificates \
        curl \
        libpcre2-8-0 \
        mariadb-client \
        rclone \
    && apt-get install -y --no-install-recommends --only-upgrade apt libapt-pkg6.0 \
        libpam-modules libpam-modules-bin libpam-runtime libpam0g libzstd1 zlib1g \
        bsdutils libblkid1 libmount1 libsmartcols1 libuuid1 mount util-linux util-linux-extra \
        libc6 libc-bin login passwd \
    && rm -rf /var/lib/apt/lists/* \
    && useradd --system --uid 10001 --user-group --home-dir /opt/stepanel --shell /usr/sbin/nologin stepanel \
    && mkdir -p /opt/stepanel/web/static /var/lib/ste-panel/imports /var/www/sites \
    && chown -R stepanel:stepanel /opt/stepanel /var/lib/ste-panel /var/www/sites
COPY --from=build /out/stepanel /opt/stepanel/stepanel
COPY --from=build /out/stepanelctl /usr/local/bin/stepanelctl
COPY web/index.html /opt/stepanel/web/index.html
COPY web/static/ /opt/stepanel/web/static/
USER 10001:10001
WORKDIR /opt/stepanel
ENV HOME=/opt/stepanel \
    STEPANEL_ENV=production \
    STEPANEL_LISTEN=:8080 \
    STEPANEL_IMPORT_ROOT=/var/lib/ste-panel/imports \
    STEPANEL_BACKUP_ROOT=/var/lib/ste-panel/backups \
    STEPANEL_WEB_ROOT=/var/www \
    STEPANEL_HOME_ROOT=/var/lib/ste-panel/home \
    STEPANEL_MAIL_ROOT=/var/lib/ste-panel/mail \
    STEPANEL_NVM_DIR=/var/lib/ste-panel/nvm \
    STEPANEL_PROXY_ROOT=/var/lib/ste-panel/proxy \
    STEPANEL_VHOST_ROOT=/var/lib/ste-panel/vhosts \
    STEPANEL_APP_ROOT=/var/lib/ste-panel/apps \
    STEPANEL_MALWARE_ROOT=/var/lib/ste-panel/quarantine \
    STEPANEL_AUDIT_LOG=/var/lib/ste-panel/audit.jsonl \
    STEPANEL_JOB_STATE=/var/lib/ste-panel/jobs.json \
    STEPANEL_SESSION_STATE=/var/lib/ste-panel/sessions.json \
    STEPANEL_CONTROL_PLANE_DB=/var/lib/ste-panel/control-plane.db \
    STEPANEL_RECOVERY_ROOT=/var/www/sites/.stepanel-recovery
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=3s --start-period=10s --retries=3 CMD ["curl", "--fail", "--silent", "http://127.0.0.1:8080/readyz"]
ENTRYPOINT ["/opt/stepanel/stepanel"]

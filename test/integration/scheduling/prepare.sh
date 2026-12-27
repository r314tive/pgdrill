#!/usr/bin/env bash
set -Eeuo pipefail
umask 077
trap 'printf "Scheduling preparation failed at line %s\n" "$LINENO" >&2' ERR

[[ "$(id -u)" == 0 && "$(cat /proc/1/comm)" == systemd ]]
[[ "$(hostname)" == "${PGDRILL_SYSTEMD_NODE:?}" && "$PGDRILL_SYSTEMD_NODE" == pgdrill-systemd-* ]]
[[ ! -e /srv/pgdrill-scheduling && ! -e /etc/pgdrill && ! -e /var/lib/pgdrill ]]
input=/opt/schedule-input
out=/var/lib/pgdrill/scheduling-evidence
archive_root="pgdrill_${PGDRILL_INTEGRATION_VERSION#v}_linux_${PGDRILL_SYSTEMD_ARCH:?}"
printf '%s  %s\n' "${PGDRILL_INTEGRATION_RELEASE_ARCHIVE_SHA256:?}" /opt/pgdrill.tar.gz | sha256sum -c -

# Package installation belongs only to this disposable node, never the host.
printf '#!/bin/sh\nexit 101\n' >/usr/sbin/policy-rc.d
chmod 0755 /usr/sbin/policy-rc.d
export DEBIAN_FRONTEND=noninteractive
timeout 180 apt-get -o Acquire::Retries=1 -o Acquire::http::Timeout=20 update
timeout 300 apt-get -o Acquire::Retries=1 -o Acquire::http::Timeout=20 install -y --no-install-recommends \
  postgresql-15=15.19-0+deb12u1 postgresql-client-15=15.19-0+deb12u1
[[ "$(systemctl is-active postgresql@15-main.service || true)" == inactive ]]

mkdir /opt/pgdrill-archive
tar -xzf /opt/pgdrill.tar.gz -C /opt/pgdrill-archive --strip-components=1 \
  "$archive_root/pgdrill" "$archive_root/examples/scheduling"
useradd --system --create-home --home-dir /var/lib/pgdrill --shell /usr/sbin/nologin pgdrill
install -o root -g root -m 0755 /opt/pgdrill-archive/pgdrill /usr/local/bin/pgdrill
version=$(runuser -u pgdrill -- /usr/local/bin/pgdrill version)
[[ "$version" == "pgdrill ${PGDRILL_INTEGRATION_VERSION:?} (${PGDRILL_INTEGRATION_COMMIT:?}, "* ]]
[[ "$(/usr/lib/postgresql/15/bin/postgres --version)" == 'postgres (PostgreSQL) 15.19 '* ]]
[[ "$(/usr/local/bin/wal-g --version)" =~ ^wal-g\ version\ v3\.0\.8[[:space:]] ]]

install -d -o root -g pgdrill -m 0750 /etc/pgdrill
install -o root -g pgdrill -m 0640 "$input/cluster-a.json" /etc/pgdrill/cluster-a.yaml
install -o root -g root -m 0600 "$input/cluster-a.env" /etc/pgdrill/cluster-a.env
install -d -o pgdrill -g pgdrill -m 0700 /var/lib/pgdrill/work /var/lib/pgdrill/history \
  /var/lib/pgdrill/reports /var/lib/pgdrill/reports/cluster-a
install -d -m 0700 "$out"
install -o root -g root -m 0644 /opt/pgdrill-archive/examples/scheduling/pgdrill-cluster-a.{service,timer} /etc/systemd/system/
cp /opt/pgdrill-archive/examples/scheduling/pgdrill-cluster-a.{service,timer,cron} "$out/"
cp "$input/cluster-a.json" "$input/cluster-a.env" "$out/"
printf '%s\n' "$version" >"$out/version.txt"
systemd --version >"$out/systemd.txt"
uname -a >"$out/kernel.txt"
cp /etc/os-release "$out/os-release"
dpkg-query -W >"$out/packages.txt"
/usr/local/bin/wal-g --version >"$out/walg.txt"

install -d -m 0755 /srv/pgdrill-scheduling
install -d -o postgres -g postgres -m 0700 /srv/pgdrill-scheduling/source /srv/pgdrill-scheduling/socket
install -d -o postgres -g pgdrill -m 0750 /srv/pgdrill-scheduling/repository
runuser -u postgres -- bash "$input/source.sh"
chgrp -R pgdrill /srv/pgdrill-scheduling/repository
chmod -R g+rX /srv/pgdrill-scheduling/repository
runuser -u pgdrill -- test ! -w /srv/pgdrill-scheduling/repository
cp /srv/pgdrill-scheduling/source/server.log "$out/source.log"
(cd /srv/pgdrill-scheduling/repository && find . -type f -print0 | sort -z | xargs -0 sha256sum) >"$out/repository-before.sha256"
systemd-analyze verify /etc/systemd/system/pgdrill-cluster-a.service /etc/systemd/system/pgdrill-cluster-a.timer
systemctl daemon-reload
systemctl show pgdrill-cluster-a.service -p User -p Group -p ExecStart -p NoNewPrivileges \
  -p ProtectSystem -p ProtectHome -p PrivateTmp -p ReadWritePaths -p TimeoutStartUSec \
  -p TimeoutStopUSec -p KillMode -p Restart >"$out/effective-service.txt"
timeout 180 bash "$input/lifecycle.sh"

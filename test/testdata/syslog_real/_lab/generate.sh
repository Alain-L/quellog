#!/bin/sh
# Capture real syslog output: each image boots systemd with its
# distribution's PostgreSQL and syslog daemon in their stock setup
# (PostgreSQL -> /dev/log -> journald -> rsyslog or syslog-ng), runs
# workload.sh, and the syslog file is copied out with the stderr log
# PostgreSQL wrote during the same run.
# Usage: generate.sh OUTPUT_DIR [VARIANT...]
set -eu
cd "$(dirname "$0")"
out=$1; shift
variants=${*:-debian-rsyslog debian-syslogng rocky-rsyslog}
for v in $variants; do
    docker build -q -t "quellog-syslog-$v" -f "Dockerfile.$v" . > /dev/null
    c="quellog-syslog-$v-run"
    docker rm -f "$c" > /dev/null 2>&1 || true
    docker run -d --name "$c" --hostname dbhost --systemd=always "quellog-syslog-$v" > /dev/null
    until docker exec "$c" su postgres -c 'pg_isready -q' 2> /dev/null; do sleep 1; done
    docker exec "$c" su postgres -c /usr/local/bin/workload.sh > /dev/null 2>&1
    docker exec "$c" systemctl stop postgresql
    sleep 3
    mkdir -p "$out/$v"
    case $v in
        rocky-*) syslog=/var/log/messages pglog=/var/lib/pgsql/data/log/postgresql.log ;;
        *)       syslog=/var/log/syslog   pglog=/var/lib/postgresql/17/main/log/postgresql.log ;;
    esac
    docker cp "$c:$syslog" "$out/$v/syslog.log"
    docker cp "$c:$pglog" "$out/$v/stderr.log"
    docker exec "$c" sh -c 'grep PRETTY /etc/os-release; postgres --version 2>/dev/null || ls /usr/lib/postgresql; rsyslogd -v 2>/dev/null | head -1; syslog-ng --version 2>/dev/null | head -1' > "$out/$v/env.txt"
    docker rm -f "$c" > /dev/null
done

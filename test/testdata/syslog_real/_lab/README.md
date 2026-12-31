# Real syslog captures -- lab scripts

Each directory of `test/testdata/syslog_real/` holds one run of the same workload on a server booted with
systemd, its distribution's PostgreSQL and syslog daemon in their stock
setup (PostgreSQL -> /dev/log -> journald -> syslog daemon):

| Directory | Server | PostgreSQL | Syslog daemon |
|---|---|---|---|
| `debian-rsyslog` | Debian 13 | 17 | rsyslog 8.2504 (`/var/log/syslog`) |
| `debian-syslogng` | Debian 13 | 17 | syslog-ng 4.8.1 (`/var/log/syslog`) |
| `rocky-rsyslog` | Rocky Linux 9.9 | 16.16 | rsyslog 8.2604 (`/var/log/messages`) |

Only the `log_*` settings that choose what PostgreSQL logs were changed; the
line format (`log_line_prefix`, `syslog_*`) and the syslog daemon's
configuration are the distribution's defaults. `stderr.log` is the stderr
log PostgreSQL wrote during the same run, the reference for the syslog one.

In `debian-rsyslog`, journald dropped a few messages on their way to
rsyslog (gaps in the `[N-1]` sequence numbers): its syslog file holds fewer
entries than its stderr log. The other two captures are complete.

Generated with `generate.sh` in this directory (`./generate.sh OUTPUT_DIR [VARIANT...]`,
Docker or Podman with systemd containers; tested with rootless Podman 5.4.2):
one `Dockerfile.<variant>` per server, `workload.sh` run as postgres, and
`logging.conf`, the only PostgreSQL settings changed.

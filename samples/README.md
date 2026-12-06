# Sample logs

Real logs to try quellog on. Nothing here was written by hand; only the
identifiers of the cloud captures were replaced.

## One cluster, every angle

Most files come from a single 16-minute run of a lab cluster, captured on
2026-12-06 (UTC):

- three PostgreSQL 17.12 nodes managed by Patroni 4.1.5, with three etcd
  nodes;
- pgBackRest 2.60.1 for WAL archiving, backups and replica creation, with
  a repository shared by the three nodes;
- pgBouncer 1.26.1 in front of the leader;
- `pg1` also sending its log to a stock rsyslog (Debian 13).

PostgreSQL wrote the same log as stderr, csvlog, jsonlog and syslog at once,
with `log_min_duration_statement = 0` and connections, checkpoints, lock
waits, temp files, autovacuum and recovery conflicts logged.

| File | What it is |
|---|---|
| `postgresql.log` | `pg1`, stderr |
| `postgresql.csv` | `pg1`, the same log as csvlog |
| `postgresql.json` | `pg1`, the same log as jsonlog |
| `syslog-rsyslog-debian.log` | `pg1`, the same log through rsyslog, plus the lines of the point-in-time restore instance run on the same host |
| `postgresql.log.gz`, `.log.zst`, `.tar.gz`, `.zip` | `postgresql.log` compressed and archived |
| `postgresql-pg2.log`, `postgresql-pg3.log` | the two other members, stderr |
| `pitr-postgresql.log` | the instance of the point-in-time restore, stopped by a missing WAL |
| `pgbouncer.log` | the pooler |
| `pgbackrest-<node>-main-<command>.log` | pgBackRest's own logs, per node and command |
| `patroni-pg1.log`, `patroni-pg2.log` | Patroni, text logs |
| `patroni-pg3.log` | Patroni, JSON log |

What happened, in order:

| Time | Event |
|---|---|
| 19:34 | Cluster bootstrap, stanza creation, full backup; `pg2` and `pg3` created from it |
| 19:35 | auto_explain and settings added, rolling restart |
| 19:35–19:39 | Traffic through pgBouncer (simple, prepared and extended protocol), multi-line, long and newline-led queries, errors of many SQLSTATE classes, serialization failure, lock waits, deadlock, temp files, autovacuum held back, skipped and anti-wraparound, WAL burst, auto_explain plans as text then JSON |
| 19:36 | Connection storm past `max_connections`, bad passwords, unknown user and database, clients killed mid-exchange, a backend terminated |
| 19:36–19:37 | pgBouncer saturated, `query_wait_timeout`, `client_idle_timeout`, `PAUSE`, `DISABLE`, `KILL`, refused logins |
| 19:37–19:38 | Differential and incremental backups, lock conflict, offline backup refused, backup refused while stopped, killed full backup resumed |
| 19:38–19:42 | Recovery conflict on `pg2`, WAL replay paused on `pg3`, `pg3` cut from the leader (replication slots invalidated), repository unreachable with asynchronous archiving dropping WAL |
| 19:43 | Two backends of the leader killed by SIGSEGV and SIGKILL (crash and recovery) |
| 19:43 | Switchover `pg1` → `pg2`, Patroni paused |
| 19:44 | Synchronous mode, `pg2` killed: failover to `pg3`, `pg2` rewound |
| 19:45 | `pg2` reinitialized from the pgBackRest repository |
| 19:45–19:46 | etcd cluster down 70 s: leader demoted, writes refused |
| 19:46–19:47 | Leader killed while both replicas lag: failover refused for lag |
| 19:48–19:50 | Archived WAL deleted, point-in-time restore stopped by the missing WAL, restore refused on a running node, expire, smart shutdown, pgBouncer restart and shutdown |

## Commands

```
quellog postgresql.log                       # PostgreSQL
quellog postgresql.log pgbouncer.log         # + pgBouncer
quellog postgresql.log pitr-postgresql.log pgbackrest-*.log   # + pgBackRest
quellog postgresql*.log patroni-*.log        # + Patroni, with every member's PostgreSQL log
quellog postgresql*.log pitr-postgresql.log pgbouncer.log pgbackrest-*.log patroni-*.log --html   # everything
```

`postgresql.csv`, `postgresql.json`, `syslog-rsyslog-debian.log` or a
compressed variant can replace `postgresql.log` in any of them.

## Other platforms

Real captures from elsewhere, also used by quellog's tests
(`test/testdata/`):

| File | Source |
|---|---|
| `syslog-syslogng-debian.log` | PostgreSQL 17 through a stock syslog-ng, Debian 13 |
| `syslog-rsyslog-rocky.log` | PostgreSQL 16 through a stock rsyslog, Rocky Linux 9 |
| `rds-overnight.log` | Amazon RDS, a night of traffic |
| `rds.log`, `rds.csv`, `rds.json` | Amazon RDS, short samples in each log format |
| `cloudsql.log`, `cloudsql.json` | Google Cloud SQL, one hour as log lines and as a Cloud Logging export |
| `cnpg.jsonl` | CloudNativePG 1.28 (PostgreSQL 16), `kubectl logs` of a pod |

Public IP addresses, cloud project and instance identifiers were replaced.

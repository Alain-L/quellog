# Sample logs

Real logs to try quellog on. Nothing here was written by hand; only the
identifiers of the cloud captures were replaced.

## A day in the life of an online shop

Most files come from one run of a lab cluster, captured on 2026-12-07
(UTC): a day of an online shop compressed into half an hour, one simulated
hour every 75 seconds of log time.

- three PostgreSQL 17.12 nodes managed by Patroni 4.1.5, with three etcd
  nodes, and HAProxy routing to the leader and to the replicas from
  Patroni's REST API;
- pgBouncer 1.26.1 in front of HAProxy, in transaction mode;
- pgBackRest 2.60.1 archiving asynchronously and backing up to a repository
  shared by the three nodes;
- `pg1` also sending its log to a stock rsyslog (Debian 13).

The shop (customers, products, orders, payments, a job queue, an audit log)
is used by its own actors, each with its user, `application_name` and host:

| Actor | User | Application | Goes through |
|---|---|---|---|
| Web front, 14 threads: browsing, search, product pages (N+1 queries), checkouts, profiles | `shop_web` | `shop-web` | pgBouncer |
| Workers: job queue (`FOR UPDATE SKIP LOCKED`), payments, restocks | `shop_worker` | `shop-worker` | pgBouncer |
| Batch: nightly import (`COPY`, upserts), purge, materialized view, exports | `shop_batch` | `shop-etl` | HAProxy, leader |
| BI tool: monthly reports, cohorts, basket analysis | `shop_bi` | `Metabase` | HAProxy, replicas |
| Monitoring, every 15 seconds on each node | `monitor` | `postgres_exporter` | each node |
| The DBA | `postgres` | `psql` | HAProxy, leader |

Traffic follows the day: quiet at night, rising in the morning, peaks at
lunch and in the evening. PostgreSQL wrote the same log as stderr, csvlog,
jsonlog and syslog at once, with `log_min_duration_statement = 0` (100 ms for
the batch role), connections, checkpoints, lock waits, temp files,
autovacuum and recovery conflicts logged; `archive_timeout` is 30 seconds;
the BI role's `statement_timeout` is 5 seconds.

What happened:

| Day | In the logs | Event |
|---|---|---|
| 02:00 | 01:13 | Nightly full backup |
| 03:00 | 01:15 | Legacy sync: 4 workers insert 120,000 rows into `audit_log`, one transaction each; it ages the table into anti-wraparound vacuums |
| 06:16 | 01:19 | Maintenance window: auto_explain enabled, rolling restart of the three nodes |
| 09:01 | 01:22 | Deploy v2 of the web app: restart (clients cut mid-exchange), new code reading `orders.coupon` before its migration, a new slow "also bought" query |
| 09:20 | 01:23 | Migration adds `orders.coupon` |
| 10:01 | 01:23 | Incremental backup |
| 10:29 | 01:24 | `CREATE INDEX CONCURRENTLY` fixes the slow query |
| 11:00 | 01:25 | A worker leaves a transaction open: rows pile up that vacuum cannot remove |
| 11:40 | 01:25 | The DBA terminates it and sets `idle_in_transaction_session_timeout` |
| 12:00 | 01:26 | Lunch peak: a restock job and checkouts lock the best sellers in opposite orders (deadlocks); auto_explain switched to JSON |
| 12:20 | 01:26 | pgBouncer pool raised from 8 to 16 (RELOAD) |
| 12:48 | 01:27 | An accounting export streams `order_items` slowly in one long transaction |
| 13:05 | 01:27 | A migration rewriting `order_items` fails on `lock_timeout`, then waits behind the export; checkouts queue behind it, pgBouncer clients time out |
| 14:06 | 01:28 | Planned switchover `pg1` → `pg2`, pgBouncer paused around it |
| 15:00 | 01:30 | Worker password rotated in PostgreSQL but not in pgBouncer: server logins fail |
| 15:20 | 01:30 | pgBouncer's userlist fixed (RELOAD) |
| 16:01 | 01:31 | Incremental backup |
| 16:30 | 01:31 | Repository disk full (a forgotten copy): archive pushes fail, the asynchronous queue drops WAL |
| 17:30 | 01:33 | Repository cleaned, archiving recovers |
| 19:00 | 01:35 | Network flap between `pg3` and the leader; a backend of the leader crashes (SIGSEGV), crash recovery |
| 20:00 | 01:36 | The leader's host is lost: failover to `pg1`, `pg2` rewound when it comes back |
| 21:01 | 01:37 | etcd loses its quorum: the leader steps down, HAProxy has no primary, then etcd is back |
| 22:03 | 01:38 | `pg3` rebuilt from the pgBackRest repository |
| 23:00 | 01:40 | Nightly vacuum and expire; a supplier feed with a negative price hits the new check constraint |
| 23:58 | 01:41 | Restore drill: a point-in-time restore to the 18:00 state stops on the WAL lost at 16:30 |
| 00:00 | 01:11 | pgBouncer restarted for an upgrade, end of the day |

| File | What it is |
|---|---|
| `postgresql.log` | `pg1`, stderr |
| `postgresql.csv` | `pg1`, the same log as csvlog |
| `postgresql.json` | `pg1`, the same log as jsonlog |
| `syslog-rsyslog-debian.log` | `pg1`, the same log through rsyslog |
| `postgresql.log.gz`, `.log.zst`, `.tar.gz`, `.zip` | `postgresql.log` compressed and archived |
| `postgresql-pg2.log`, `postgresql-pg3.log` | the two other members, stderr |
| `pitr-postgresql.log` | the instance of the restore drill, stopped by the missing WAL |
| `pgbouncer.log` | the pooler |
| `pgbackrest-<node>-main-<command>.log` | pgBackRest's own logs, per node and command |
| `patroni-pg1.log`, `patroni-pg2.log` | Patroni, text logs |
| `patroni-pg3.log` | Patroni, JSON log |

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

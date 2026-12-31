# Test fixtures

Every log here is read by a test, except `autoexplain/`. A fixture comes
from one of three sources:

- **real**: written by a real PostgreSQL, pgBouncer, pgBackRest or Patroni,
  on a lab or a cloud instance, never edited (except anonymization, noted
  below);
- **lab**: real PostgreSQL output from a containerized lab, with the
  scripts that produced it;
- **hand-written**: small cases that pin one behaviour or one bug.

## Main set (root)

One run of an earlier version of the lab in `_lab/` (PostgreSQL 17.7, the
same traffic written in every log format at once):

| File | Format | Read by |
|---|---|---|
| `stderr.log` | stderr | most integration tests, the shard-parity tests of `analysis/`, `summary_test.go` (against `golden.json`) |
| `csvlog.csv` | csvlog | format parity (`comprehensive_test.go`, `exhaustive_test.go`), temp files, BOM |
| `jsonlog.json` | jsonlog | same as `csvlog.csv` |
| `syslog.log` | syslog, ISO timestamps | format parity, temp files, vacuum shards, syslog packaging |
| `syslog_bsd.log` | syslog, BSD timestamps | same |
| `syslog_rfc5424.log` | syslog, RFC 5424 | same |
| `golden.json` | expected `--json` report of `stderr.log` | `summary_test.go` |
| `stderr.log.gz`, `stderr.log.zst` | compressed `stderr.log` | format sniffing, stream engine |
| `stderr.zip`, `stderr.7z` | archived `stderr.log` | `comprehensive_test.go` (tar, tgz and tar.zst are built by the test) |

Its syslog files went through busybox `syslogd` and syslog-ng with custom
templates (see `_lab/syslog-ng.conf`); `syslog_real/` has the output of
stock syslog daemons. `comprehensive/stderr.log` comes from the current
lab (PostgreSQL 17.9), read by `pgbackrest_test.go` and by the web
contract and visual tests (`web/tests/`).

## Hand-written cases (root)

| File | Pins | Read by |
|---|---|---|
| `sql_simple.log`, `sql_extended.log`, `sql_prepared.log` | SQL report per protocol | `sql_formats_test.go`, shard-parity tests |
| `sql_normalization_edge_cases.log` | query normalization | `sql_normalization_test.go` |
| `counter_h1.log` | `SET` counted as utility, not `SELECT` | `counters_test.go` |
| `counter_h3.log` | lock average wait over acquired locks only | `counters_test.go` |
| `counter_h6.log` | a genuine 0 ms minimum duration | `counters_test.go` |
| `clientio.log` (+ `clientio_connections.golden.json`) | client I/O failures | `summary_test.go` |
| `skip.log` (+ `skip_maintenance.golden.json`) | skipped autovacuum and autoanalyze | `summary_test.go` |
| `repro_fatal.log` | FATAL counts across shards (real lines, host renamed) | shard-parity tests of `analysis/` |

## Directories

| Directory | Source | Read by |
|---|---|---|
| `syslog_real/` | real: stock Debian and Rocky servers, rsyslog and syslog-ng, with the stderr log of the same run; see `_lab/README.md` inside | `regressions_formats_test.go` |
| `cloud/` | real: an RDS night (`rds_overnight.log`), RDS samples in each format, one hour of Cloud SQL as log lines and as a Cloud Logging export. Public IP, project and instance identifiers replaced | `regressions_cloud_test.go` |
| `cnpg/` | real: `kubectl logs` of a CloudNativePG 1.28 pod (PostgreSQL 16) | `regressions_formats_test.go` |
| `error_classes/` | real: the same nine errors as csvlog, jsonlog, stderr with `%e` and stderr in verbose mode. User name replaced | `regressions_formats_test.go` |
| `pgbouncer/` | real: one directory per lab run, with its `MANIFEST.md` (ground truth) and `_lab/` | pgBouncer tests (`test/`, `cmd/`), `web/tests/` |
| `pgbackrest/` | real: one directory per lab run, see `README.md` and `_lab/` | pgBackRest tests (`test/`, `analysis/`), `web/tests/` |
| `patroni/` | real: one directory per lab run, with its `MANIFEST.md` and `_lab/` | `patroni_test.go` |
| `regressions/` | hand-written, see `README.md` | `regression_corpus_test.go` (every file, against its goldens) and targeted `regressions_*_test.go` |
| `autoexplain/` | lab: auto_explain plans as text and JSON in each log format | none yet, to be replaced by a broader lab capture |
| `_lab/` | the lab of the main set (`generate_fixtures.sh`, Docker Compose) | none |

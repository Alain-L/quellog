# Changelog

All notable changes to this project will be documented in this file.

## [0.15.0] - 2026-12-31

### Added
- **`--follow` with `--split`: a day-by-day dashboard**: `--follow --split 1d --html` rewrites a report with one period per day; the page opens on today and keeps the day on screen across its reloads, moving to the new day at midnight. Each period's charts span the whole period, midnight to midnight for a day, the running day filled up to now. `--split` used to refuse `--follow`. A day the log has moved past is computed once: each cycle reads again only the files that changed or hold today's entries, and analyzes today alone (on 10 days of daily files, a cycle went from 0.5 s to 0.06 s). The days the `--last` window overlaps are shown whole.
- **The report names the log's time zone**: the HTML time slider reads `01:20 – 01:42 UTC`, `10:00 – 11:00 CET` or `+0545`, `CET/CEST` across a daylight saving change; the JSON summary gives it as `timezone`, next to `utc_offset_minutes`.
- **An HTML report written by `--follow` reloads itself**: the page reloads at the `--interval` of the cycles and comes back where it was scrolled; a background tab waits until it is shown. The footer says `auto-refresh every 5m`. A report written without `--follow` does not change.
- **The browser demo reads pgBouncer logs**: dropped alone or together with PostgreSQL, pgBackRest or Patroni logs, a pgBouncer log gives the pooler report the command line gives; it used to be refused. Split periods stay PostgreSQL's alone, as on the command line.
- **One example in the browser demo, the whole of `samples/`**: "See example report" now opens the lab cluster of `samples/` (three PostgreSQL members, pgBouncer, pgBackRest and Patroni, 25 files), every section of the report filled from one run. It replaces the three separate examples; `?demo=pgbouncer`, `?demo=pgbackrest` and `?demo=patroni` open it on their section.

### Fixed
- **The WAL distance chart's axis reads on any day**: on a day with little WAL, every tick read `0` (megabytes rounded to the unit); they now keep their decimals (`0.025`, `0.05`…). The first bar no longer covers the axis labels either (`100` read `10`).
- **An empty HTML section no longer suggests a wrong setting**: a quiet day, or the day just begun, showed "No data available… Check: `log_lock_waits = on`" in most sections, though the setting was on. It now reads "Nothing logged in this period. Needs `log_lock_waits = on`. Filters can also leave it empty."
- **The summary's start and end read in one zone**: when `log_timezone` changed in the window, the text and Markdown summaries gave `2026-12-09 21:27:01 UTC` to `2026-12-10 00:26:45 CET`; both now read in the zone of the last entry.
- **A file's format is announced once per run**: on a large input (over about 256 MB once decompressed, such as 30 days of logrotate files), the sharding gate detected the format of each file again, so `detected stderr/syslog format (unknown extension) file=postgresql.log.1` came out twice, and each rotated `.gz` twice under two names (its path, then the bare name of its content).
- **`--split` keeps a day written in two zones as one period**: on the daylight saving day, or when `log_timezone` changes (UTC, then CET), the day came out as two periods with the same label, one of them under a midnight an hour off (the CEST hours of 29 March 2026 filed under "2026-03-28"). Periods now follow the day the log shows. With `--follow`, the running file read again from today's midnight no longer adds, every cycle, one more period of the day before.
- **Logs in a numeric time zone are read in every format**: a timestamp in a half-hour zone (`+0545` Nepal, `+0430` Afghanistan, `-0330` Newfoundland-style offsets tzdata writes) could not be read, so its lines, often the whole file, were dropped; and a csvlog in any numeric zone (`+08` too) was refused as not CSV.
- **A time zone the machine does not know is no longer read as UTC**: on a machine in UTC, a log written in `CET`, `EST`, `JST` or `+08` was read with a zero offset, shifting the true instants (the events' timestamps, `utc_offset_minutes`) by the zone's offset. Common abbreviations and numeric zones now keep their offset; an ambiguous one (`CST`, `IST`) is still read as UTC, now with a warning.
- **`--last` no longer slides with the time zones**: it compared the log's clock to the machine's, so a log written in another zone lost the first hours of the window or, on a server behind the log's zone (a container in UTC reading a log in Paris time, a machine in New York reading one in UTC), its last ones — the freshest of `--follow`, whose default window is `--last 24h`. It now counts back from now in true instants; a syslog line dated without a zone (`Dec 19 20:45:14`) is still taken on the machine's clock. `--begin`/`--end` keep matching the log's clock.
- **`--follow` no longer repeats its detection notices every cycle**: a file's format, or an archive member skipped, is announced the first time it is read and again only if it changes; each cycle then logs a single `cycle done` line with its duration. With the default 30 s interval, a rotated `postgresql.log.1` used to add 2,880 identical lines a day to the journal. Errors are still logged every cycle.
- **Reports written with `-o` are replaced whole**: the file was emptied, then written, so a reader (a web server serving the HTML report, a tool reading the JSON, especially with `--follow`) could find it empty or half written, and a run stopped while writing left a truncated report. The report is now written next to it and renamed over it once complete, with the owner, group and permissions the file had or would have had; a symbolic link keeps pointing at it. A pipe or a device (`-o /dev/stdout`), a report in a directory where no file can be created, and one whose owner or group cannot be kept, are still written in place. A run stopped while it reads the logs (Ctrl-C, `systemctl stop`, the terminal closing) no longer writes a report of the part it had read over the previous one: it writes none and, outside `--follow`, ends in error.
- **A query's host kept the client port in csvlog**: csvlog's `connection_from` (`10.0.0.1:54321`) and a `%r` prefix (`10.0.0.1(54321)`) carry the port, so a query's top hosts and its slowest run listed each connection as a host of its own. The port is left out, as in the global host tables.
- **The average session time could be diluted**: it divided the summed session times by every disconnection, including those without a session time, where `session_stats` divides by the sessions that carried one. It now uses the same count.
- **No parameters for the slowest run on PostgreSQL 17**: PostgreSQL 17 writes `DETAIL:  Parameters: $1 = ...` where quellog only read `parameters:`, so `--sql-detail` and the HTML query detail showed no slowest run with its parameters. Reading them also showed that a `bind` line's parameters were given to the previous execution of the same backend (`BEGIN` with `$1 = '1903'`); they no longer are.
- **csvlog and jsonlog: a statement's DETAIL in its query text**: their parameters or prepare text became part of the query (`... where aid = ? detail: parameters: ? = ?`), so the same query had another ID and text than in a stderr log, and an execution whose DETAIL held `parameters:` was not counted at all. The DETAIL is now read as in a stderr log, parameters included: the three formats of the same log give the same queries.
- **Event IDs with `log_error_verbosity = verbose`**: the SQLSTATE PostgreSQL then writes ahead of the message (`42P01: relation ...`) was part of the pattern, so an error got another ID and a message starting with `?:`. It is left out: the same error gets the same ID whatever the verbosity.
- **Replication slots invalidated by `max_slot_wal_keep_size` were not counted**: PostgreSQL writes `invalidating obsolete replication slot "..."`, which quellog did not recognize.
- **Anti-wraparound vacuums that are not aggressive were not counted as such**: `automatic vacuum to prevent wraparound of table ...` counted as a plain vacuum; only the aggressive form was recognized. In Markdown, the anti-wraparound count is no longer nested under the aggressive one.
- **pgBackRest's own logs dropped together in the browser demo**: read as several files, they were not named, so the report listed none of them and a failure's detail lines (`repo1: [FileOpenError] …`) were not joined to it; `archive-get` failures and missing segments were also miscounted. Each file is now named as on the command line, and the report is the command line's.
- **Misleading "No data available" in the HTML report**: an empty section only said "Check: `log_checkpoints = on`", even when the setting was on and a filter had left the section empty (`--dbname` also drops instance-level entries such as checkpoints). It now adds "The filters can leave it empty." (#7).
- **No connection count with `--dbname`, `--dbuser` or `--appname`**: PostgreSQL logs `connection received` before it knows the database, user or application (`db=[unknown]`), so the filter dropped it and the connection report was missing (no CONNECTIONS & SESSIONS section in text, "No data available" in HTML). The line is now kept when a later line of the same session passes the filter (#7).
- **Syslog logs lost most of their queries when compressed, piped or opened in the browser demo**: a `.gz` or `.zst` syslog log, one read from standard input, or one dropped on the demo page was read line by line, so the lines PostgreSQL numbers `[N-2]`, `[N-3]`… were not joined back to their message, and a query whose text starts on such a line was lost (181 queries instead of 1385 on a test log). These inputs now reassemble the message per process, as a plain file does, and give the same report.
- **Syslog logs dated in ISO 8601 or RFC 5424 mixed up their sessions**: the backend PID is in the syslog header (`postgres[102]:`, `postgres 31001 -`), and quellog read the line counter that follows (`[9-1]`) in its place. Lines of one session were not told from another's: the peak of concurrent sessions was wrong, sessions were listed as orphans, a plan or a query could be given to another session's statement, an error lost the query that caused it, and `--dbname`, `--dbuser` or `--appname` gave no connection count. The PID is now the header's, as with the classic `Dec 19 20:45:14` date.
- **rsyslog's `#011` in query texts**: rsyslog, the default syslog daemon of Debian and Red Hat, writes the tab that indents a multi-line query as `#011`. It stayed in the query text, so `select abalance, #011 bid` was reported apart from the same query read from the stderr or CSV log, under another ID, and a query starting on a new line was filed under no type. The tab is now restored, and real captures from stock Debian and Rocky servers are part of the tests.

### Performance
- **A split HTML report needs less memory**: the report's zstd encoder, at its strongest level, was built anew for each period and each `--follow` cycle; it is built once. On 10 days of logs split by day, the peak went from 225 to 157 MB and the run from 0.42 to 0.32 s.
- **Database, user and application filters are faster in the browser demo**: 3 to 10% on the logs measured.

## [0.14.1] - 2026-11-21

### Fixed
- **The header line of `-E`, `-Q`, `--sql-performance` and `--sql-overview`** gave the number of timed SQL queries as the entries processed: 485 for a 35 394-entry log, 0 for a pgBackRest or Patroni log. It now counts the entries as the full report does.
- **Text cut off in the Summary card of the HTML report**: when a server fragment and its detail were longer than half the card (`1 replication termination last 16:20:02`), the other column was pushed out of the card and clipped (`1 stream reconr`). A long fragment now wraps in its half.

### Security
- **A log value could run code from a Copy button of the HTML report**: in the event and query detail windows, a backslash before a quote in a message or a query closed the button's JavaScript string, and the rest of the value ran when Copy was clicked (stored XSS). Backslashes and carriage returns are now escaped. Reported and fixed by NagamoTeur (#10).
- **`golang.org/x/text` v0.41.0 and `golang.org/x/sys` v0.44.0**: they fix GO-2026-6629, GO-2026-5970 and GO-2026-5024, present in the binary although quellog does not call the affected functions.

## [0.14.0] - 2026-11-18

### Added
- **Patroni log support**: quellog recognizes Patroni logs (text, `journalctl` output or JSON) and reports the cluster they describe: the leader at the end and since when, each leader change as a switchover or a failover with the time spent without a leader, DCS incidents, failovers refused for replication lag, and a timeline of bootstraps, demotions, promotions, pg_rewind, reinit and pauses. Given with the PostgreSQL logs, each leader change lists what PostgreSQL logged around it. Available in text, Markdown, JSON, YAML and as an HTML section. The text and Markdown reports are synthetic by default; `--patroni-detail` gives the detailed one. Each warning and error has an `er-`/`wa-` ID that `--event-detail` takes. Not supported in this release: Patroni logs inside an archive (skipped with a warning; extract them) and Patroni logs read from standard input.
- **pgBackRest support**: quellog reports on pgBackRest's own log files and on its lines in a PostgreSQL log whose `archive_command`/`restore_command` runs it, from any input quellog reads (plain, compressed, archives, stdin), in text, Markdown, JSON/YAML and HTML. The text and Markdown section is synthetic by default; `--pgbackrest-detail` (every stanza) or `--pgbackrest-detail=<stanza>` gives the detailed view, with one timeline of every dated event. A line read both from its own file and from the PostgreSQL log counts once, whatever the order of the inputs. See `docs/pgbackrest.md`.
  - **Backups and retention**: every backup run with its outcome, size and repository, killed runs named as such, the latest full/diff/incr and its age, expire runs (a manual `expire --set` shown as such), restores with their destination and target.
  - **WAL archiving**: pushes, failures per WAL segment and timeouts, next to PostgreSQL's own `archive_command` failures and the times it gave up; the synchronous command and the async worker are counted apart, and a WAL segment dropped from a full async queue is named. Each stanza shows its last successful push, and each failure stretch whether a later push recovered it or it was still failing at the end of the log.
  - **WAL restored**: the segments `archive-get` handed to recovery, per data directory (a restored instance, a standby), and its outages. A WAL segment or `.history` file that recovery could not get, although its push is in the log, is reported as missing from the repository, and each restore says when its recovery hit such a failure.
  - **HTML section**: a card per stanza (state, age of the last full, activity over the period), per repository and of the backups still present; checks per stanza; operations, errors and warnings, each opening its detail; backup durations and sizes; WAL pushed and, when `archive-get` is logged, WAL restored, each chart with what went wrong listed under it. The demo page has a second example, a pgBackRest lab run (`demo.html?demo=pgbackrest`).
  - **Errors and warnings grouped by code**, named as pgBackRest names them (`103 - RepoInvalidError`), with the cause written under them and the failing repository of a multi-repository error. Each has an `er-`/`wa-` ID that `--event-detail` takes, as PostgreSQL's events do: occurrences over time, commands, and the first occurrence in full.
  - **Counts pgBackRest did not log read "not logged"**, never 0: at the default console level an `archive_command` logs only its errors, and the summary then gives PostgreSQL's failure count. `--begin`/`--end` restrict the pgBackRest report to the window and say so; `--dbname`, `--dbuser`, `--exclude-user`, `--appname` and section options leave it out, and `--split` periods stay PostgreSQL's alone.
- **pgBouncer log support**: quellog auto-detects [pgBouncer](https://www.pgbouncer.org/) connection-pooler logs, plain, compressed or archived, and renders a pooler report in text, Markdown, JSON, YAML and HTML. The text and Markdown reports are synthetic by default, and the text one fits in 80 columns; `--pgbouncer-detail` gives the detailed one. It shows request throughput, network I/O, and transaction, query and pool-wait times to the microsecond, with the highest snapshot average of each and its time in the detailed view; before pgBouncer 1.23, whose `wait` is a queue depth, the pool wait is shown as clients queued. Each warning and error has a `wa-`/`er-`/`fa-` ID that `--event-detail` takes.
- **The pooler's story, not only its totals**: each report names the pooler (listen address, release, files) and sets its starts, shutdowns, reloads and console commands such as `PAUSE` against its traffic: an activity table, one row per snapshot or per time bucket, gives the queries per second as a bar, the worst query time and pool wait of the row and the events that fall in it, and the HTML report draws the same as bar charts with the events marked on them. The stretches during which clients queued are listed in HTML and JSON with their start, end and peak, sessions are split by close reason and by who ended them, the client or the pooler, and every distinct error comes with its first and last occurrence.
- **Several poolers, and PostgreSQL alongside**: poolers passed together, or archived together, get a report each, while a rotated or restarted pooler's files are read as one. PostgreSQL and pgBouncer logs passed together, even inside one archive, give the PostgreSQL report followed by the pooler one (a top-level `pgbouncer` list in JSON); a section flag (`--summary`, `--events`, …) leaves the pooler section out of the text, Markdown, JSON and YAML reports, as it does the pgBackRest and Patroni ones. `--split` is rejected while a pooler log is given, even as an archive member, as it is with a Patroni log.
- **The pooler report says what it could not see**: it states the lines it read alongside the entries it understood, and when `log_connections`, `log_disconnections` or `stats_period` leave a section empty it says so, naming the setting in HTML. Not supported in this release: syslog captures (`syslog = 1`), pooler logs read from standard input, and the browser demo.
- **The browser demo takes several files at once**, each read on its own as the CLI reads its arguments, so a Patroni cluster is given as one log per member. An example on a Patroni lab run joins the pgBackRest one.

### Changed
- **The browser demo parses faster**: its WebAssembly module is now built for speed rather than size, 13 to 24% faster on the logs measured, for a page about 170 KB heavier.
- **The Summary time slider fits short captures**: a capture shorter than a day sits on the smallest round window that holds it, from 5 minutes to 12 hours, instead of a thin sliver of a 24-hour axis.

### Fixed
- **`--yaml` no longer emits the null keys `--json` already omitted**: an empty optional block is now absent from both instead of appearing as `null` in YAML, as `docs/exports.md` promises.
- **Markdown tables were misaligned on non-ASCII text**: column widths counted bytes, so a cell holding an em dash or an accented letter shifted its row. Widths now count characters.
- **`--event-detail` histogram on short spans**: when the occurrences spanned less than about twelve minutes, every bar had the same label and showed the total count. Labels now show seconds, or milliseconds, when the bars need them.
- **The HTML report's Format badge for compressed and archived input**: a `.csv.gz` or an archive of CSV logs read STDERR; it now names the format of the logs inside, the first one's for an archive mixing formats.
- **A log file of a single line without a final newline was rejected** (`no newlines found in file`); it is now read.
- **`quellog --version` on a binary built from source** read `dev (commit: none, built: unknown)`; `go build` and `go install` now report the version Go records, a tag or a pseudo-version between tags, with the commit and its date.

### Security
- **Decompression libraries updated**: `klauspost/compress` v1.20.4 fixes a panic on crafted zstd frames, reachable through `.zst` inputs (GO-2026-6865), and `andybalholm/brotli` v1.2.8 fixes unbounded allocations on crafted brotli streams, reachable through `.7z` inputs (GO-2026-6888). Building from source now requires Go 1.25.

## [0.13.0] - 2026-09-24

### Added
- **Anti-wraparound autovacuums are counted separately**: the Maintenance section breaks out the forced freezes logged "to prevent wraparound" from the aggressive-vacuum total. They are the actual sign of transaction-ID exhaustion, and were previously lost in that count. Shown in the text, Markdown, JSON (`anti_wraparound_vacuum_count`) and HTML reports.

### Changed
- **Flatter HTML report style**: muted section titles instead of solid coloured bands, squared cards without hover shadow, hairline table headers and a denser vertical rhythm. Presentation only.
- **Maintenance panels are regular tables**: Autovacuum and Autoanalyze now share the headers, borders and row heights of every other table in the report, instead of a bespoke list layout.
- **Documentation realigned with current behaviour**: every user page was checked against the actual CLI output and corrected where it had drifted. Building from source now includes the required `go generate ./web/...` step, `--quiet` and `NO_COLOR` are documented, and the screenshots show the new style.

### Fixed
- **Average lock wait was understated**: the total wait was divided by every lock event, still-waiting ones included, instead of by the acquired locks that carry a measured wait (on one sample, 1m18s instead of 7m43s). Fixed in every output format.
- **`SET` statements were counted as `SELECT`**: a prefix collision filed them under SELECT/DML instead of UTILITY, skewing the query-type breakdown. SET query IDs now start with `et-` instead of `se-`, so an ID noted from an earlier report no longer resolves with `--sql-detail`.
- **A genuine 0 ms minimum query duration was lost**: zero doubled as the "unset" marker, so the next query overwrote it.
- **An empty time window no longer reads as an unreadable file**: when filters such as `--last 1h` leave nothing to analyze, the error blamed only the file format. It now points at the filters too.

### Security
- **Release binaries are built with a supported Go**: v0.12.0 was compiled with Go 1.24.0, whose standard library has flaws on paths quellog uses: escaping bypasses leading to XSS in `html/template`, which renders the HTML report (GO-2026-4980, GO-2026-4982, GO-2026-4865, GO-2026-4603, GO-2026-6091), and unbounded allocations on GNU sparse entries in `archive/tar`, which reads tar inputs (GO-2025-4014, GO-2026-4869). Binaries are now built with Go 1.27. The browser demo does not reach this code.
- **Decompression libraries updated**: `ulikunitz/xz` v0.5.15 fixes a memory leak on corrupted LZMA streams, reachable through `.7z` inputs (GO-2025-3922). `klauspost/compress`, which decodes gzip and zstd, moves from the retracted v1.18.1 to v1.18.7. Output is unchanged on every supported format.

## [0.12.0] - 2026-07-29

### Added
- **Client I/O failures**: the Connections section now reports clients that vanished mid-exchange (`could not send/receive data to/from client`), broken down by direction, reason and database.
- **Skipped autovacuums/autoanalyzes**: the maintenance sections now surface relations whose autovacuum/autoanalyze was skipped on a lock (count + affected tables), flagging tables starved of maintenance.
- **Logs with a literal prefix before the timestamp now parse**: a `log_line_prefix` with a constant literal ahead of `%t`/`%m` previously defeated format detection; the shared prefix is now detected and stripped automatically.
- **Full example report in demo mode**: a "See example report" link on the drop zone loads a bundled example log through the normal pipeline, so the report (cost map, split, every section) can be explored without supplying a file.
- **Build version on the processing line**: the CLI output now starts with the version (e.g. `quellog v0.12.0 – …`), so saved output identifies its build.

### Performance
- **Large stderr logs analyze 15-25% faster**: data-parallel analysis engine shards backends across CPU cores by PID. Engages automatically on large stderr files.
- **Large CSV logs parse ~40% faster**: a parallel segment parser splits big CSV files, mirroring the stderr/JSON parallel paths.
- **CSV parsing allocates ~half as much memory**: a single-pass, zero-copy CSV scanner replaces the standard-library reader, cutting CSV-path allocations by roughly 50%.
- **Faster reports on session- and lock-heavy logs**: anchored analyzer gates, per-worker buffer reuse and callback-free sweep-line sorts cut wall time by up to a third on large stderr files.
- **Compressed logs parse in parallel**: large gzip/zstd stderr logs are parsed by a worker pool, up to ~30% faster; smaller (rotated) logs stay on the sequential path, so a directory of small `*.log.zst` isn't fanned out across many concurrent decoders.
- **The HTML report is a few percent smaller**: multi-line CSS comments are now stripped from the embedded stylesheet, and the compressed payload is base64url-encoded so its bytes are no longer escaped inside the template's JS string.
- **Lock and temp-file analysis retain less memory on busy logs**: lock events are stored with interned fields and no longer pin their source log line — ~30% lower peak retention on a lock-heavy capture — and temp-file events are compacted the same way. Output is unchanged.

### Changed
- **Time filter is an always-visible range slider in the Summary card**: replaces the Time dropdown and re-filters on release. Multi-day logs split the slider by day.
- **`--json` output is stable run-to-run and across machines**: event-occurrence lists are sorted ascending, PID-sharded runs order per-execution lists canonically (timestamp, query id, duration), prepared-statement name lists are kept in a canonical order, and vacuum/analyze elapsed totals are rounded to the source precision — so the output no longer depends on the core count or on float-summation order. (These canonicalizations change a few serialized values versus v0.11.0.)

### Fixed
- **Analyzing multiple files at once is now deterministic**: rotated log sets were parsed with non-deterministic interleaving; files are now analyzed in order, so output is byte-stable.
- **Lock metrics count each re-lock of the same resource as its own episode**: when a backend re-locks the same object, `total_events` and `acquired_events` stay in step.
- **Lock timeline no longer repeats "still waiting" re-logs**: PostgreSQL re-logs "still waiting" once per deadlock_timeout while a backend waits; the events list held a row per re-log instead of one per wait episode (the counts were already per-episode). Now consistent.
- **Time-series charts show the date on multi-day spans**: their x-axes were time-only (`00:00`, `06:00`, …), ambiguous across days; they now add the date at each day boundary, like the concurrent-sessions chart already did.
- **Report duration tile no longer shows `0s` for spans of 24h or more**: the HTML report's duration now renders days (e.g. `1d`, `2d3h`) instead of dropping a day-formatted value.
- **Maintenance elapsed times rounded to the microsecond**: a cumulative vacuum/analyze time could display e.g. `2s` for a true `3.0s` total due to float-summation noise; the rounded value is now correct and stable.
- **Time-filtering the report kept several cards on stale or reformatted values**: after moving the time slider, SQL min/max/median/p99 lost their hour tier (a `1h 12m 50s` max showed as `72m`), temp-file totals changed number format, and the checkpoints "Too Frequent" count stayed at the full-log value while its section shrank. They are re-aggregated correctly now.
- **Connections now fully re-scope under the report's time filter**: previously only the connection count re-scoped while the session stats and the per-user/database/host tables stayed on full-log values.
- **The SQL duration-distribution band disagreed with the CLI**: the HTML re-bucketed queries by their average duration instead of using the exact per-execution distribution the report already carries; it now matches the `--full` text output.
- **The query-detail modal's duration histogram never rendered**: it read a field that no longer exists, so every value was zero and the block was dropped.
- **Split-report period-heatmap bounds could read "00:00 … 00:00"**: an intraday split spanning more than one day rendered both ends dateless; they now carry the date when the split crosses days.
- **Charts kept stale colors after a theme switch**: toggling dark/light left existing charts mixing old and new colors until the next reload; they now repaint on toggle.
- **HTML report could fail to load on older browsers**: it relied on `Intl.DurationFormat` with no fallback; a local formatter now covers browsers that lack it.
- **Standalone report: tooltips and the filter dropdown are positioned correctly again**: the standalone CSS minifier stripped the spaces inside `calc(100% + 4px)`, which Chrome then dropped, mispositioning them (the CLI report was unaffected).
- **In-browser WASM tool handles more uploads**: tar archives no longer ingest macOS `._*` sidecar files (which corrupted format detection), stream-written zips (Java `ZipOutputStream`, server-side "download as zip", …) now extract correctly by reading the zip's central directory instead of the zeroed local headers, and the dev build loads its WASM module and zstd decoder again.
- **Checkpoint chart's "Other" series now counts every non-timed/WAL trigger**: it hardcoded two trigger names, so others (e.g. `immediate force wait wal`) were dropped from the chart while the Other stat card still counted them; chart and card now agree.
- **Query-detail modal's Lock Waits block renders again**: it read per-query fields that don't exist (average/max wait, lock-type breakdown); it now shows the real acquired- and still-waiting wait times.
- **Duration/time parsing in the report UI**: the Blocking Queries table mis-read a sub-second wait (`512 ms` as 512 minutes) and dropped hours from multi-hour waits, skewing its sort and totals; microsecond/nanosecond session durations rendered as seconds and sorted as zero. All corrected.
- **Logs mixing timezone offsets render each event in its own offset**: lock and temp-file events were all rebased into the timezone of the first event seen, shifting the displayed clock of later events across a daylight-saving change or a mixed-offset multi-file set (the absolute instant and ordering were always correct).
- **The event-detail modal showed timestamps in the wrong clock**: its First/Last-seen cards rendered in UTC and its occurrences sparkline in the viewer's local timezone, so on any non-UTC log the three references (cards, sparkline, section tables) disagreed — near midnight the cards could even land on the previous day. All three now use the log's own clock.
- **More report sections re-scope under the time slider, and the rest are flagged**: the temp-file top-queries table, the top events and the SQL query mix now re-aggregate to the selected window; sections that cannot be recomputed in the browser (the events severity distribution, locks, maintenance, and the SQL Overview per-dimension tables — by database, user, host and application) are marked "whole-log" instead of silently showing full-log figures as filtered.
- **The in-browser analyzer no longer silently drops rotated logs from a zip upload**: it accepted only exact `.log`/`.csv`/`.json` names, so a zip of `/var/log/postgresql/` kept the live log but dropped `postgresql.log.1`, `postgresql.log.2.gz`, the Debian `…-main.log.1`, etc.; rotated names are recognized now, the same rotated history the CLI parses.
- **logrotate `dateext` rotated logs in tar archives are parsed**: a member named with logrotate's `dateext` convention (`postgresql.log-20260320`, `postgresql.log-20260320.gz`) was skipped as unsupported — the rotation matcher only accepted a `.`-separated numeric/date suffix, and a compressed dateext member cannot be recognized by content — so a dateext-rotated history in a tarball was dropped. The `-` separator is recognized now, in the CLI and in the browser.
- **Time-filtered temp-file totals are byte-exact**: they were rebuilt by re-parsing rounded display strings and drifted from the CLI; they now sum the exact byte sizes the payload carries.
- **The filtered-view SQL grand total was 1000x too small**: the total query duration was divided by 1000 a second time (the value was already in milliseconds); it renders correctly under the time filter now.
- **Charts leaked observers and the cost map could fail to repaint**: chart rebuilds now disconnect their ResizeObservers (stale observers had kept firing `setSize` on destroyed charts) and the cost map destroys before it recreates.

### Internal
- **Internal cleanup**: removed dead code and de-duplicated the `output/` renderers into shared helpers, with no change to any output (byte-identical on the sample matrix).
- **Web report internals restructured**: the report's JavaScript was split into per-section modules and its chart builders unified behind shared factories, under a new JS test net, with no change to the rendered report (0-pixel diff on the sample matrix).
- **CI runs the web JS test net**: the JavaScript unit tests and the window-ABI / CSS / data-key contract linters now gate merges (previously local-only via `make test-web`); the pixel-visual harness stays local (system Chrome + macOS baselines).

## [0.11.0] - 2026-06-23

### Added
- **SERVER section**: a server-lifecycle timeline — starts, restarts, shutdown types, backend crashes (by signal), crash recovery and hot configuration changes — together with replication health (stream reconnects, conflicts with recovery and the queries they cancelled, invalidated slots, terminations).
- **Split reports** (`--split <interval>`): partition an HTML report into selectable time periods (`1d`, `3h`, `5m`, …) with a period navigator and a volume heatmap, in a single self-contained file.
- **Cost map** (SQL Performance, HTML): an interactive log-log scatter of every query by execution count × average duration, coloured by cumulative time, with iso-cost and top-1%/10% Pareto reference lines.
- **Maintenance detail**: AUTOVACUUM and AUTOANALYZE as separate sections; autovacuum continuation lines parsed (buffer/WAL/tuple/system usage, per-table elapsed); per-table stats for up to 200 tables; sortable tables in HTML.
- **Prepared statements**: capture prepared-statement names and the parameters of each query's slowest run, shown in `--sql-detail`.
- **`--sql-detail` dimensions**: top databases, users, applications and hosts for the selected query.
- **Event triggering queries**: the queries that most often triggered each event pattern (Pareto), in `--event-detail` and the HTML event modal.
- **Temp files per query**: min/max/average temp-file size per query, plus the largest single temp file.
- **Multi-format export in one pass**: combine `--html`/`--md`/`--json`/`--yaml` in a single run — parsing and analysis happen once.
- **Plan shortcut**: a per-row button in the HTML query table to open a query on explain.dalibo.com.

### Changed
- **`in (...)` normalization**: long `IN ($1, $2, …)` lists collapse to `in (...)` so identical queries aggregate together.
- **Progress bar for every format**: the live progress bar now shows for `--html`/`--json`/`--yaml`/`--md` on a TTY for large inputs, not just text output.
- **Markdown tables** aligned across the report so the raw Markdown reads cleanly.
- **Normalization** preserves the case of double-quoted identifiers.

### Fixed
- **`--begin` / `--end` are wall-clock bounds**: a zoneless timestamp matches the moment the log clock reads it, in any timezone (was treated as UTC).
- **Input robustness**: strip a leading UTF-8 BOM; detect gzip/zstd by magic bytes when the extension is wrong or missing; detect tar members by content; report a truncated/partial file as a partial success (warning) instead of "no files could be parsed"; overflow-safe parsing; reject overflowing `d`/`w`/`y` durations instead of wrapping.
- **`--errors` in JSON/YAML**: restricted to the error classes, like text and Markdown.
- **`--follow`**: invalid flag combinations fail up front instead of looping every cycle.
- **HTML report**: escape log-derived content (XSS); fix a crash on very large logs, lock-duration sorting, and lock-wait formatting (now matches the CLI).
- **Determinism**: stable tie-breaks for map-derived sorts and cross-PID lock resolution.
- **Misc**: `FormatBytes` TB scale; a mislabeled `--sql-detail` average; write/close errors surfaced on output files; a JSON buffer-aliasing bug.

### Performance
- **Parallel segment parsing** of large stderr and JSON-lines inputs: up to **1.5× faster on multi-gigabyte stderr** logs and **up to 6× on gigabyte-scale JSON-lines** logs. Plus a fast-path decoder for canonical PostgreSQL timestamps, the inline analyzers sharded across goroutines and fed in batches, bounded SQL marker scans, and 1 MB CSV read buffering.

## [0.10.0] - 2026-05-07

### Added
- **Per-event drill-down**: every event pattern gets a stable short id (`<sev>-<4-char-hash>`, e.g. `fa-6K1G`, `er-Qr5p`) shown in the `--events` output. Use `--event-detail` (`-E`) to open a full report for one or more patterns: full raw message, occurrences-over-time bar chart, first/last seen, frequency. Same drill-down available in the HTML report as a click-to-detail modal with uPlot sparkline + copy buttons.
- **Aggressive vacuum counter**: `automatic aggressive vacuum` operations counted separately, surfaced as an amber stat-card in the HTML maintenance section.
- **`--last` / `--window` extended units**: `d` (days), `w` (weeks), `y` (years) in addition to the existing `s`/`m`/`h`. Example: `--last 1d`, `--last 5y`.
- **Live progress bar** on stderr for large parses (TTY only, > 500 MB total input).
- **`--open`**: launches the generated HTML report in the default browser. Cross-platform (`open` / `xdg-open` / `cmd /C start`), skipped when stderr is not a TTY or `CI=` is set.
- **`completion` subcommand**: `quellog completion bash|zsh|fish|powershell` writes a completion script to stdout (Cobra-generated).
- **`--quiet` / `-q`**: suppress INFO logs (keep WARN/ERROR). Useful for cron and CI invocations.
- **`NO_COLOR` env var**: respected — disables ANSI codes in text output.

### Changed
- **HTML report**: per-event click-to-detail modal with occurrences-over-time sparkline + copy-id and copy-message buttons.
- **Parser & analyzer pipeline**: zero-copy `[]byte` through `StderrParser`, zero-copy JSON via gjson, msgBuf reuse for CSV. Locks/TempFiles/SQL always run in dedicated goroutines (200 MB gate dropped). Worker count picked from file size profile.
- **Streaming JSON output**: big sections (`sql_performance.queries`, executions, lock and temp-file events, sessions, connections) stream item-by-item instead of `MarshalIndent` on the full slice.

### Fixed
- **Connection peak**: now computed via sweep-line over session events instead of a streaming counter that undercounted re-used PIDs. Orphan sessions (received with no logged disconnect) flushed at Finalize.
- **`application_name=` truncation**: long values with embedded spaces were cut at the first space.
- **Histogram sort**: deterministic across runs (lexicographic tie-break on equal-minute buckets).
- **`--errors --json` empty section**: the events section was hidden when `--errors` was selected; now it's surfaced (and YAML inherits).
- **HTML Blocking Queries dedup**: the table aggregated raw lock events, so a single wait re-logged every `deadlock_timeout` (default 1s) appeared multiple times. Deduped by unique wait.
- **Severity counts**: `summary.error_count` / `fatal_count` etc. were always zero; now aggregated from `EventAnalyzer`.
- **Zero-offset timezones**: parser now normalizes `+0000` to UTC across platforms (was producing different goldens between macOS and Linux).
- **`--full` text output**: the flag was plumbed but the text renderer never read it. Now it does.
- **WASM progress bar**: replaced the CSS-animated bar (blocked by tinygo's cooperative scheduler during the parse) with a static "Crunching log entries…" label.
- **HTML chart dblclick reset**: uPlot's built-in dblclick auto-fitted to the current data extent, which after a zoom equals the zoomed range — so dblclick "reset" stayed stuck. Replaced with an explicit handler that mirrors the Reset button.
- **HTML SQL chart tooltip**: missing `fmt` import surfaced as `ReferenceError` on every cursor move over the SQL Performance chart (silent in production, visible only in DevTools).

### Performance
- **Memory footprint**: roughly −80 % RSS on multi-gigabyte stderr corpora (−87 % with `GOGC=20`). Heavy analyzers (SQL, connections) moved to chunked parallel-slice storage; connection metrics expose iterators instead of materializing slices.
- **Streaming session distribution**: P² sketch replaces the materialized duration array — constant memory regardless of session count.
- **WASM**: tinygo linear-memory ceiling pressure cut on big browser logs.

### Removed
- **mmap parser path** (`parser/mmap_parser.go`, -605 LOC): the buffered path took over after a year of optims focused on it.

### Internal
- **Structured logging**: `log` → `slog` (enables `--quiet`).
- **Graceful shutdown**: `context.Context` propagated through the analysis orchestration; SIGINT no longer leaves goroutines hanging.
- **Test corpus**: 29 themed fixtures + JSON/MD goldens regenerable via `go test -update`.
- **CI hardening**: blocking `staticcheck` and `gofmt -s` steps; runs on push and PR for `dev`.
- **Refactor**: `LockAnalyzer.Process` split (385 → 47 LOC + 11 helpers); WASM pipeline unified on `analysis.AggregateMetrics` + `parser.FilterStream` (-62 %).

## [0.9.0] - 2026-04-16

### Added
- **auto_explain support**: Capture and display execution plans from `auto_explain` in text, markdown, JSON, and HTML (with Visualize button to explain.dalibo.com)
- **Checkpoint frequency warnings**: Parse `checkpoints are occurring too frequently` messages with interval tracking
- **WAL distance/estimate**: Extract WAL generation stats from checkpoint complete messages, with chart in HTML
- **WAL rate / flush rate**: I/O throughput metrics for checkpoint writes
- **Blocking queries**: Extract blocking PID from lock DETAIL lines, resolve to blocking query via PID tracking
- **TCL separation**: Transaction control statements (BEGIN/COMMIT/ROLLBACK) in dedicated tab
- **7z archive support**: Parse `.7z` archives with LZMA/LZMA2 compression
- **YAML export** (`--yaml`): Structured output compatible with gomplate templates
- **Duration formatting**: Sessions > 24h displayed as `5d 19h55m` instead of `139h55m`
- **All session rows**: `--connections` flag shows all rows (no top-10 limit)

### Changed
- **HTML report polish**: Improved layout, sortable tables, chart legends, scroll hints, better concurrent sessions chart
- **Documentation**: Complete rewrite — 2-tab layout (Documentation + How-tos), streamlined from 3166 to 992 lines

### Fixed
- **Lock counting**: Deduplicate lock events — count each contention once, not every repeated "still waiting" message
- **Lock query association**: Fix regression where lock query tables were empty for logs without `log_min_duration_statement`
- **JSON plan formatting**: Prevent panic on malformed auto_explain plan text
- **Session filter**: Fix concurrent sessions chart disappearing on time filter
- **Application name spaces**: Handle multi-word `application_name` in comma-separated log_line_prefix
- **Non-PostgreSQL log lines**: Skip pgBackRest/WAL-G lines captured by logging_collector via archive_command
- **Event normalization**: Handle linguistic apostrophes in message grouping
- **Archive rotated logs**: Support rotated log filenames (e.g. `postgresql.log.2026-03-23-10`) in tar archives
- **Path traversal protection**: Validate paths in tar archive entries

### Performance
- Streaming P² median for session stats (no full sort)
- Skip filter channel hop when no filters active
- Increase channel buffer from 24k to 64k entries
- Optimize isPlanMessage and LockAnalyzer fast-path

## [0.8.0] - 2026-02-08

### Added
- **ZIP archive support**: Transparent handling of `.zip` files in CLI (Go `archive/zip`) and browser, with nested compressed entries (`.gz`, `.zst`)
- **CNPG direct log format**: Parse raw `kubectl logs` output from CloudNativePG pods
- **Web Components**: Accessible, reusable UI components replacing string-based DOM generation (`<ql-tabs>`, `<ql-modal>`, `<ql-dropdown>` with search & multi-select, `<ql-tooltip>`)
- **Time filtering for HTML reports**: Client-side time range filtering with slider and date-picker modes
- **`--json-compact` flag**: Minified JSON output (~40% smaller)
- **Temp files combined chart**: Toggle between count and size views in HTML; CLI histogram for temp file size distribution
- **Vacuum space recovered in HTML**: Removed/dead tuples space in maintenance section with total recovered tile
- **Checkpoint frequency histogram**: Checkpoint rate (events/min) in CLI text output
- **PNG export for sql-detail charts**: Export individual SQL query charts as PNG images
- **Dark mode auto-detection**: Respect `prefers-color-scheme` system preference on first load

### Changed
- **Frontend modularization**: Monolithic app.js split into ES modules bundled via esbuild (Go API)
- **Build system**: Replaced Python build script with Go-native `//go:generate` pipeline + Makefile
- **Code quality**: Fixed race condition on CSV timestamp cache, fixed silent test failures, renamed Go identifiers per conventions, removed dead code, replaced deprecated APIs

### Performance
- **Streaming JSON encoder**: Reduced allocations for large JSON exports
- **WASM Uint8Array input**: `quellogParseBytes()` avoids UTF-8 round-trip for binary data
- **O(n log n) sort**: Replaced O(n²) bubble sort in syslog PID emission ordering

## [0.7.0] - 2026-01-21

### Added
- **Enhanced event hierarchy**: 3-level structure (Severity > SQLSTATE Class > Message) for better error analysis
- **SQLSTATE grouping**: Errors grouped by PostgreSQL error class (e.g., "23 - Integrity Constraint Violation")
- **Continuous monitoring mode**: `--follow` flag for real-time log surveillance with periodic refresh

### Changed
- **Events section overhaul**: Clearer display with severity percentages and message deduplication
- **Output functions refactored**: JSON and Markdown exports now accept `io.Writer` for flexible output targets
- **Parser modularization**: Split `stderr_parser.go` into focused modules for maintainability

### Improved (Accessibility)
- **Modal dialogs**: ARIA attributes (`role="dialog"`, `aria-modal`, `aria-labelledby`)
- **Focus management**: Focus trap in modals, focus restoration on close
- **Keyboard navigation**: Enhanced dropdown search with keyboard support
- **Tabs pattern**: Proper ARIA roles for tabbed interfaces

## [0.6.0] - 2025-12-20

### Added
- **Standalone HTML reports**: `--html` flag generates self-contained HTML files with embedded zstd-compressed JSON data, decoded client-side via fzstd
- **Comprehensive report mode**: `--full` flag displays all sections with detailed SQL analysis
- **CloudNative-PG (CNPG) support**: Parse Kubernetes-wrapped PostgreSQL logs from CNPG operator
- **Session events in JSON**: Raw connection start/end times for client-side concurrent sessions visualization

### Changed
- **JSON duration fields**: Replaced duration strings with `duration_ms` numeric fields for programmatic access

### Fixed
- **Event detection**: Prevented false positive ERROR counts in event analysis
- **Lock formatting**: Consistent duration formatting for lock wait times

## [0.5.0] - 2025-12-03

### Added
- **Syslog RFC5424 and BSD support**: Full parsing of RFC5424 structured syslog and BSD-style syslog formats
- **Automatic `log_line_prefix` detection**: Heuristic-based detection achieving 100% metadata extraction accuracy
- **SQL overview report**: `--sql-overview` flag with query category breakdown (DML/DDL/TCL/UTILITY) and type distribution
- **Enhanced client statistics**: `--clients` now shows activity counts, cross-tabulations, and `[X more...]` indicators
- **Concurrent sessions histogram**: Visual distribution of simultaneous database connections over time
- **Detailed session analytics**: Enriched connection statistics with session duration percentiles
- **Dedicated JSON exports for SQL analysis**: `--sql-summary --json` and `--sql-detail --json` produce focused exports

### Changed
- **Performance optimizations**:
  - CSV and temp file parsing optimizations
  - Analyzer pre-filters ~2x faster processing
  - Parallel TempFileAnalyzer with SQL analyzer
  - Fast-path event type and vacuum detection
- **Test infrastructure overhaul**: Comprehensive fixtures across 6 formats (stderr, CSV, JSON, syslog, syslog_bsd, syslog_rfc5424) with format parity validation
- **Enriched Markdown exports**: Connections and clients sections now include detailed analytics

### Fixed
- **User double-counting**: Resolved duplicate user counts in entity metrics
- **Syslog parsing**: Improved timestamp and metadata extraction for edge cases
- **Histogram consistency**: Fixed extractPrefixFields alignment issues
- **Flag validation**: `--json` and `--md` flags now properly rejected when used together

## [0.4.0] - 2025-11-21

### Added
- **Enhanced SQL summary report**: Section headers for TEMP FILES and LOCKS, improved metrics display
- **Visual histograms in SQL detail**: TIME, TEMP FILES, and LOCKS distribution charts
- **Markdown export for SQL reports**: `--sql-summary` and `--sql-detail` now support `--md` flag
- **SQL formatter**: Readable formatting for normalized queries in `--sql-detail`
- **Relative time filtering**: `--last` flag for time-based queries (e.g., `--last 24h`, `--last 7d`)
- **Error class reporting**: `--errors` flag for SQLSTATE-based error analysis
- **SQLSTATE extraction**: Support for CSV and JSON log formats
- **Stdin streaming**: Accept logs from stdin with `-` argument
- **Host/client tracking**: Entity metrics now include host information
- **Comprehensive MkDocs documentation**: Complete user guide with examples
- **Basic log format detection for cloud providers**: AWS RDS/Aurora, Azure Database, and Google Cloud SQL PostgreSQL

### Fixed
- **Query table display**: Column width calculation based on available terminal space
- **Error classes**: SQLSTATE now displayed correctly in events section
- **File access errors**: Improved handling for inaccessible files
- **JSON export**: Flag validation for incompatible combinations

## [0.3.1] - 2025-11-13
### Fixed
- **Display formatting**: Fixed tempfiles and locks table presentation
  - Fixed SQLID column alignment and table header widths
  - Fixed query tables visibility in `--sql-summary` output
- **File scanning**: Fixed zstd format detection for directory traversal
- **Code organization**: Extracted histogram computation to dedicated module (`output/histogram.go`)

## [0.3.0] - 2025-11-11
### Added
- **Lock event analysis**: Complete lock tracking with acquired/waiting events, wait times, and query association
  - Lock type and resource type distribution
  - "Acquired locks by query" and "Most frequent waiting queries" tables
  - `--locks` flag for focused lock reports

- **Temporary file analysis**: SQL query association with 99.79% coverage
  - Multi-pattern recognition across stderr, CSV, and JSON formats
  - Support for STATEMENT, QUERY field, and CONTEXT associations
  - PID-based fallback matching
  - Top queries by temp file size with cumulative statistics

- **Compression and archive support**: Transparent compressed log handling
  - gzip/pgzip (.gz), zstd (.zst, .zstd), and tar archives (.tar, .tar.gz, .tar.zst)
  - Nested compression handling with automatic format detection

- **Memory-mapped I/O**: Zero-copy stderr parsing (3% faster, 60% fewer allocations)
- **Adaptive parallelization**: File size-based worker allocation for optimal performance

### Changed
- **Performance optimizations**:
  - Parallel SQL analysis: up to 20% faster on large files
  - LRU normalization cache: Eliminates 99.97% of redundant normalizations
  - IndexByte fast-path for lock and parsing operations
  - Memory footprint reduced up to 50% on workloads with query repetition

- **SQL normalization**: Improved handling of numeric literals and edge cases
- **Test coverage**: Added format equivalence tests and SQL normalization edge case tests
- **Deterministic output**: Consistent query ordering across runs

### Fixed
- **Query normalization**: Standalone numeric literals (e.g., "id = 123") now correctly normalize to "id = ?"

## [0.2.0] - 2025-10-31
### Added
- **JSON log format support**: Native PostgreSQL jsonlog format detection and parsing
- **CSV log format support**: Full CSV log parsing capability
- **Automatic format detection**: Intelligent detection for stderr/syslog, CSV, and JSON formats
- **Streaming pipeline architecture**: ~35% performance improvement on larger files through reduced contention
- **Markdown export**: Export reports in Markdown format
- **Enhanced histograms**: Visual bar charts for query duration and load distribution
- **Checkpoint reporting**: Detailed per-event analysis with breakdown by event type
- **JSON summary export**: Complete metrics export including histogram data and autovacuum details
- **Modular text output**: Per-section flags to show/hide report sections
- **Non-regression tests**: Comprehensive test suite for reliability

### Changed
- **Major refactoring**: Reorganized cmd, parser, and analysis packages for better maintainability
- **Optimized parsing**: Multiple performance improvements including:
  - String operation optimizations (~10% faster on large files)
  - Increased bufio.Scanner buffer for better I/O performance
  - Optimized autovacuum analysis (up to 50% improvement)
  - Optimized temporary file parsing (+23% performance)
  - Memory optimization by passing data by reference
- **Improved syslog support**: Better date format parsing and handling
- **Enhanced format detection**: More reliable log format identification
- **SQL ID generation**: Switched to optimized base64 query IDs
- **Harmonized histograms**: Consistent width across all bar charts

### Fixed
- **Division by zero**: Fixed crash in query load histogram for very short time ranges
- **JSON detection**: Corrected JSONL (newline-delimited JSON) format detection
- **Last line parsing**: Fixed bug where last log line was skipped
- **Checkpoint duration**: Corrected checkpoint duration measurement
- **Table sorting**: Fixed sorting issues in maintenance reports
- **Session time extraction**: Improved connection metrics accuracy

### Removed
- `--grep` flag: Favor standard Unix tools (grep, awk) for raw log filtering

## [0.1.0] - 2025-02-17
### Added
- Initial release with PostgreSQL stderr format parsing
- CLI interface with time-based filters (begin, end, window)
- Attribute filters (database, user, application)
- General log metrics reporting (errors, warnings, vacuums, checkpoints)
- SQL performance reporting (slowest, most frequent, most time-consuming queries)
- Detailed SQL query information extraction
- Test data in `testdata/` directory
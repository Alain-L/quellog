# Continuous Monitoring with --follow

Use `--follow` to re-parse log files at a regular interval and refresh
the report automatically.

## Basic usage

```bash
quellog --follow /var/log/postgresql/*.log
```

By default, this analyzes the last 24 hours and refreshes every 30
seconds. The full report is re-printed to the terminal on each cycle.
Press `Ctrl+C` to stop.

On stderr, each file's format is announced on the first cycle, and again
only if the file is new or its format changes; every cycle then logs one
`cycle done` line with its duration. Errors are logged every cycle.

## Custom interval and time window

Adjust the refresh interval with `--interval` and the lookback window
with `--last`:

```bash
quellog --follow --interval 1m --last 1h /var/log/postgresql/*.log
```

This refreshes every minute and only considers the last hour of log
entries.

## HTML dashboard

Combine `--follow` with `--html` and `-o` to produce a regularly-rewritten
HTML dashboard that reloads itself:

```bash
quellog --follow --interval 5m --html \
  -o /tmp/quellog-dashboard.html \
  /var/log/postgresql/*.log
```

Open `/tmp/quellog-dashboard.html` in a browser. quellog rewrites the
file on each refresh cycle, and the page reloads at the same interval
(the footer says so), back where it was scrolled. A background tab waits
until it is shown again. Time-range zoom and filters start over at each
reload. A report written without `--follow` stays a plain snapshot.

### Day by day

Add `--split 1d` for one period per day, with the period navigator in the
Summary tile as a calendar:

```bash
quellog --follow --interval 1m --last 10d --split 1d --html \
  -o /var/www/html/quellog.html /var/log/postgresql/*.log
```

The page opens on today, its charts from `00:00` to `24:00`, filled up to
now. Pick another day: the reloads keep it on screen, and when today is on
screen at midnight the page moves to the new day by itself. The days the
window overlaps are shown whole, the oldest one too.

A day the log has moved past is computed once and kept: each cycle reads
again only the files that changed or hold today's entries, and analyzes
today alone. With one log file a day or an hour (PostgreSQL's default
`log_filename`), a cycle reads just the current file; a single file
rotated weekly is still read whole, though only today is analyzed.

## JSON output for external tools

Feed structured data to monitoring pipelines or alerting systems:

```bash
quellog --follow --interval 1m --json \
  -o /tmp/quellog.json \
  /var/log/postgresql/*.log
```

The JSON file is overwritten on each cycle.

## Running in the background

Use a systemd service or cron to keep quellog running unattended.

**systemd** -- create `/etc/systemd/system/quellog-monitor.service`:

```ini
[Unit]
Description=quellog continuous log monitoring
After=postgresql.service

[Service]
Type=simple
ExecStart=/usr/local/bin/quellog --follow --interval 1m --last 10d \
  --split 1d --html -o /var/www/html/quellog.html /var/log/postgresql/*.log
Restart=on-failure
User=postgres

[Install]
WantedBy=multi-user.target
```

**cron** -- periodic snapshots without `--follow`:

```bash
0 * * * * /usr/local/bin/quellog --last 1h --html --quiet \
  -o /var/www/html/quellog.html /var/log/postgresql/*.log > /dev/null
```

`--quiet` (`-q`) drops the informational messages written to stderr
(processing summary, format detection, archive entries skipped, follow-mode
notices) and the progress bar, and keeps warnings and errors. The `Report
saved to …` confirmation goes to stdout, hence the redirect: cron then mails
only when something went wrong.

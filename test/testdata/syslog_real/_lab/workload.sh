#!/bin/sh
# Workload run as postgres: concurrent pgbench sessions (interleaved
# multi-line syslog messages), multi-line, long and newline-led queries, errors with
# DETAIL/HINT, lock waits, a deadlock, temp files and a checkpoint.
set -e
cd /tmp
createdb bench
pgbench -q -i -s 2 bench

# Multi-line statements, and one longer than syslog's ~900-byte split.
long_in=$(seq -s ', ' 1 400)
cat > mixed.sql <<SQL
\set aid random(1, 200000)
SELECT abalance,
       bid
  FROM pgbench_accounts
 WHERE aid = :aid;
SELECT count(*) FROM pgbench_accounts WHERE aid IN ($long_in);
UPDATE pgbench_branches
   SET bbalance = bbalance + 1
 WHERE bid = 1 + :aid % 5;
SQL

# Concurrent clients: the syslog lines of their messages interleave.
pgbench -n -c 8 -j 4 -T 30 -R 12 bench > /dev/null &
pgbench -n -c 4 -j 2 -T 30 -R 6 -f mixed.sql bench > /dev/null &

# Queries sent with a leading newline, as psql -c or an ORM may: in
# syslog their text starts on the [N-2] line.
for i in $(seq 1 60); do
    psql -X -q bench -c "
SELECT count(*)
  FROM pgbench_history
 WHERE tid = $((i % 10 + 1));" > /dev/null
    sleep 0.4
done &

# Errors with DETAIL, HINT and STATEMENT lines.
psql -X -q bench <<'SQL' || true
CREATE TABLE uniq (id int PRIMARY KEY, note text);
INSERT INTO uniq VALUES (1, 'a');
INSERT INTO uniq VALUES (1, 'b');
SELECT 1 / 0;
SELECT no_such_function(1);
SELECT * FROM no_such_table;
SQL

# Lock wait: one session holds a row lock for 3 s.
psql -X -q bench -c "BEGIN; UPDATE uniq SET note = 'x' WHERE id = 1; SELECT pg_sleep(3); COMMIT;" &
sleep 0.5
psql -X -q bench -c "UPDATE uniq SET note = 'y' WHERE id = 1;"
wait $!

# Deadlock between two sessions.
psql -X -q bench -c "INSERT INTO uniq VALUES (2, 'c');"
psql -X -q bench -c "BEGIN; UPDATE uniq SET note = 'p' WHERE id = 1; SELECT pg_sleep(1); UPDATE uniq SET note = 'p' WHERE id = 2; COMMIT;" &
psql -X -q bench -c "BEGIN; UPDATE uniq SET note = 'q' WHERE id = 2; SELECT pg_sleep(1); UPDATE uniq SET note = 'q' WHERE id = 1; COMMIT;" || true
wait $! || true

# Temp files.
psql -X -q bench -c "SET work_mem = '64kB'; SELECT aid FROM pgbench_accounts ORDER BY abalance, filler LIMIT 5;" > /dev/null

wait
psql -X -q bench -c "CHECKPOINT;"
sleep 12

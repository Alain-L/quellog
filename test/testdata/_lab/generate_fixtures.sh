#!/bin/bash
# =============================================================================
# generate_fixtures.sh - Generate realistic PostgreSQL test logs
# =============================================================================
# Usage: ./generate_fixtures.sh [DURATION_MINUTES]
#   Default: 60 minutes. Credible from 10 minutes to 24 hours.
#
# 3 CLIENT HOSTS (with distinct roles):
# - webapp (172.28.0.10): Web application with bursty traffic
# - batch  (172.28.0.20): Batch jobs with heavy queries, temp files, bulk ops
# - admin  (172.28.0.30): DBA workstation for maintenance
#
# OUTPUT: 4 log formats in test/testdata/comprehensive/

# set -e disabled: many docker compose exec commands intentionally fail
# (connection saturation, error scenarios, deadlocks)
set +e

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_ROOT="$(cd "$SCRIPT_DIR/../../.." && pwd)"
OUTPUT_DIR="$PROJECT_ROOT/test/testdata/comprehensive"

TOTAL_MINUTES=${1:-60}
TICK_SECONDS=${TICK_SECONDS:-30}  # One tick = 30 seconds
TOTAL_TICKS=$(( TOTAL_MINUTES * 60 / TICK_SECONDS ))

# Colors
RED='\033[0;31m'; GREEN='\033[0;32m'; YELLOW='\033[1;33m'
BLUE='\033[0;34m'; CYAN='\033[0;36m'; NC='\033[0m'

log_info()   { echo -e "${BLUE}[INFO]${NC} $1"; }
log_success(){ echo -e "${GREEN}[OK]${NC} $1"; }
log_warn()   { echo -e "${YELLOW}[WARN]${NC} $1"; }
log_error()  { echo -e "${RED}[ERROR]${NC} $1"; }
log_phase()  { echo -e "${CYAN}[PHASE]${NC} $1"; }

# =============================================================================
# Helpers
# =============================================================================
exec_webapp() {
    local db="${1:-app_db}" user="${2:-app_user}" app="${3:-webapp}"
    shift 3
    docker compose exec -e PGAPPNAME="$app" -T webapp psql -h postgres -U "$user" -d "$db" \
        -v ON_ERROR_STOP=0 "$@" 2>&1
}

exec_batch() {
    local db="${1:-app_db}" user="${2:-batch}" app="${3:-batch_job}"
    shift 3
    docker compose exec -e PGAPPNAME="$app" -T batch psql -h postgres -U "$user" -d "$db" \
        -v ON_ERROR_STOP=0 "$@" 2>&1
}

exec_admin() {
    local db="${1:-postgres}" user="${2:-admin}" app="${3:-pgadmin}"
    shift 3
    docker compose exec -e PGAPPNAME="$app" -T admin psql -h postgres -U "$user" -d "$db" \
        -v ON_ERROR_STOP=0 "$@" 2>&1
}

exec_postgres() {
    docker compose exec -T postgres psql -U postgres "$@" 2>&1
}

wait_for_postgres() {
    log_info "Waiting for PostgreSQL to be ready..."
    for i in {1..60}; do
        if docker compose exec -T postgres pg_isready -U postgres >/dev/null 2>&1; then
            log_success "PostgreSQL is ready"
            return 0
        fi
        sleep 1
    done
    log_error "PostgreSQL did not become ready in time"
    return 1
}

# percent returns the tick number corresponding to X% of the total duration.
percent() { echo $(( TOTAL_TICKS * $1 / 100 )); }

# =============================================================================
# WEBAPP: Traffic patterns
# =============================================================================
webapp_burst() {
    local intensity=$1
    for i in $(seq 1 $((intensity * 3))); do
        exec_webapp app_db app_user webapp -c "
            SELECT id, username, email FROM users WHERE id = $((RANDOM % 10 + 1));
        " >/dev/null &
        exec_webapp app_db app_user webapp -c "
            INSERT INTO orders (user_id, amount, status)
            VALUES ($((RANDOM % 10 + 1)), $((RANDOM % 500 + 10)).99, 'pending')
            RETURNING id;
        " >/dev/null &
        exec_webapp app_db app_user webapp -c "
            UPDATE orders SET status = 'processing', updated_at = NOW()
            WHERE id = $((RANDOM % 100 + 1)) AND status = 'pending';
        " >/dev/null &
        exec_webapp app_db app_user webapp -c "
            INSERT INTO sessions (user_id, token, ip_address, expires_at)
            VALUES ($((RANDOM % 10 + 1)), md5(random()::text),
                    '192.168.1.$((RANDOM % 254 + 1))', NOW() + interval '1 hour');
        " >/dev/null &
    done
    wait
}

webapp_normal() {
    for i in {1..3}; do
        exec_webapp app_db app_user webapp -c "
            SELECT u.username, COUNT(o.id) as order_count
            FROM users u LEFT JOIN orders o ON u.id = o.user_id
            WHERE u.id = $((RANDOM % 10 + 1)) GROUP BY u.username;
        " >/dev/null &
        exec_webapp app_db app_user webapp -c "
            SELECT * FROM products WHERE category = 'widgets' ORDER BY price LIMIT 10;
        " >/dev/null &
    done
    wait
}

webapp_quiet() {
    exec_webapp app_db app_user webapp -c "SELECT 1 AS heartbeat;" >/dev/null
}

# App with spaces in name (tests application_name parsing)
webapp_with_spaces() {
    exec_webapp app_db app_user "PostgreSQL JDBC Driver" -c "
        SELECT id, username FROM users WHERE id = $((RANDOM % 10 + 1));
    " >/dev/null &
    exec_webapp app_db app_user "ITE TaskScheduler - sp_computeallkpis" -c "
        SELECT COUNT(*) FROM orders WHERE status = 'pending';
    " >/dev/null &
    exec_webapp app_db app_user "Django ORM v4.2" -c "
        SELECT * FROM products WHERE category = 'gadgets' LIMIT 5;
    " >/dev/null &
    wait
}

# =============================================================================
# BATCH: Heavy operations
# =============================================================================
batch_populate_large_table() {
    local count=${1:-50000}
    exec_batch app_db batch batch_loader -c "
        INSERT INTO large_transactions (user_id, amount, status, metadata, description)
        SELECT
            (random() * 10 + 1)::INTEGER,
            (random() * 10000)::DECIMAL(15,2),
            (ARRAY['pending','completed','failed','refunded'])[floor(random()*4+1)::int],
            jsonb_build_object('source','batch','batch_id',gs,'timestamp',NOW()),
            repeat('Transaction data for analytics processing ', 5)
        FROM generate_series(1, $count) gs;
    "
}

batch_tempfile_queries() {
    # Large sort — will exceed 256kB work_mem
    exec_batch app_db batch batch_sort -c "
        SELECT * FROM large_transactions
        ORDER BY amount DESC, created_at, transaction_id
        LIMIT 10000;
    " >/dev/null &

    # Large aggregation
    exec_batch app_db batch batch_agg -c "
        SELECT status, user_id, COUNT(*), SUM(amount), AVG(amount)
        FROM large_transactions
        GROUP BY status, user_id
        ORDER BY SUM(amount) DESC;
    " >/dev/null &

    # Self-join (large hash table)
    exec_batch app_db batch batch_join -c "
        SELECT a.transaction_id, b.amount
        FROM large_transactions a
        JOIN large_transactions b ON a.user_id = b.user_id AND a.status = b.status
        WHERE a.amount > 5000
        LIMIT 1000;
    " >/dev/null &

    wait
}

batch_bulk_delete() {
    local count=$1
    exec_batch app_db batch batch_cleanup -c "
        DELETE FROM event_log
        WHERE id IN (SELECT id FROM event_log ORDER BY created_at LIMIT $count);
    "
}

batch_bulk_update() {
    local count=$1
    exec_batch app_db batch batch_updater -c "
        UPDATE large_transactions
        SET processed_at = NOW(), status = 'archived'
        WHERE id IN (
            SELECT id FROM large_transactions
            WHERE status = 'completed' AND processed_at IS NULL
            LIMIT $count
        );
    "
}

batch_populate_event_log() {
    local count=$1
    exec_batch app_db batch batch_events -c "
        INSERT INTO event_log (event_type, event_data, source, severity)
        SELECT
            (ARRAY['click','view','purchase','error','login','logout'])[floor(random()*6+1)::int],
            jsonb_build_object('user_id', floor(random()*100), 'timestamp', NOW()),
            'batch_import',
            (ARRAY['DEBUG','INFO','WARN','ERROR'])[floor(random()*4+1)::int]
        FROM generate_series(1, $count);
    "
}

# Fill bloat_test with wide rows (~1 KB each, ~8 rows per 8KB page)
batch_bloat_fill() {
    local count=${1:-20000}
    exec_batch app_db batch batch_bloat -c "
        INSERT INTO bloat_test (payload)
        SELECT repeat('X', 900) || lpad(gs::text, 100, '0')
        FROM generate_series(1, $count) gs;
    "
}

# Delete trailing rows from bloat_test so vacuum can truncate tail pages
batch_bloat_delete() {
    local keep=${1:-5000}
    exec_batch app_db batch batch_bloat -c "
        DELETE FROM bloat_test WHERE id > $keep;
    "
}

# COPY operations (common in batch loading)
batch_copy_load() {
    exec_batch app_db batch batch_copy -c "
        COPY (SELECT * FROM large_transactions WHERE id <= 1000) TO STDOUT WITH CSV HEADER;
    " >/dev/null

    # Generate CSV data and COPY FROM
    exec_batch app_db batch batch_copy -c "
        CREATE TEMP TABLE import_tmp (LIKE event_log INCLUDING DEFAULTS);
        INSERT INTO import_tmp (event_type, event_data, source, severity)
        SELECT 'import', '{\"via\": \"copy\"}'::jsonb, 'csv_import', 'INFO'
        FROM generate_series(1, 500);
        INSERT INTO event_log SELECT * FROM import_tmp;
        DROP TABLE import_tmp;
    "
}

# Long-running query (for SQL SUMMARY max duration)
batch_long_query() {
    local seconds=$1
    exec_batch app_db batch batch_analytics -c "
        SELECT pg_sleep($seconds),
               COUNT(*) FROM large_transactions
               CROSS JOIN generate_series(1, 100);
    " >/dev/null &
}

# =============================================================================
# ADMIN: Maintenance operations
# =============================================================================
admin_vacuum_analyze() {
    local table=$1
    exec_admin app_db admin psql -c "VACUUM ANALYZE $table;"
}

admin_check_bloat() {
    exec_admin app_db admin pgadmin -c "
        SELECT schemaname, relname, n_dead_tup, n_live_tup,
               round(n_dead_tup::numeric / NULLIF(n_live_tup,0) * 100, 2) as dead_ratio
        FROM pg_stat_user_tables
        WHERE n_dead_tup > 0
        ORDER BY n_dead_tup DESC;
    " >/dev/null
}

admin_monitoring() {
    exec_admin postgres admin pgadmin -c "
        SELECT datname, numbackends, xact_commit, xact_rollback
        FROM pg_stat_database WHERE datname NOT LIKE 'template%';
    " >/dev/null &
    exec_admin postgres admin pgadmin -c "
        SELECT pid, usename, datname, state, query_start, query
        FROM pg_stat_activity WHERE state != 'idle';
    " >/dev/null &
    wait
}

admin_create_index() {
    exec_admin app_db admin psql -c "
        CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_orders_amount ON orders(amount);
    " || true
}

admin_reindex() {
    exec_admin app_db admin psql -c "REINDEX INDEX CONCURRENTLY idx_orders_status;" || true
}

# =============================================================================
# Connection patterns
# =============================================================================
connection_burst() {
    local count=${1:-10}
    for i in $(seq 1 $count); do
        exec_webapp app_db app_user "webapp_$i" -c "SELECT pg_backend_pid();" >/dev/null &
    done
    for i in {1..3}; do
        exec_batch app_db batch "batch_worker_$i" -c "SELECT pg_backend_pid();" >/dev/null &
    done
    exec_admin postgres admin pgadmin -c "SELECT count(*) FROM pg_stat_activity;" >/dev/null &
    wait
}

# Saturate max_connections (generates FATAL: too many clients)
connection_saturate() {
    log_info "  Saturating connections (expecting FATAL)..."
    # Launch many concurrent connections — some will be refused
    for i in $(seq 1 35); do
        exec_webapp app_db app_user "flood_$i" -c "SELECT pg_sleep(2);" >/dev/null 2>&1 &
    done
    wait
}

# Gradual connection ramp: launch $count connections that hold for $duration
# seconds. Called multiple times across ticks to progressively fill slots.
# Produces a rising plateau on the Concurrent Sessions chart.
connection_storm_ramp() {
    local duration=$1
    local count=$2
    log_info "  Storm ramp: adding $count connections (hold ${duration}s)..."
    docker compose exec -e PGPASSWORD=app_pass -T webapp sh -c "
        for i in \$(seq 1 $count); do
            psql -h postgres -U app_user -d app_db -c \"SELECT pg_sleep($duration);\" >/dev/null 2>&1 &
        done
    " >/dev/null 2>&1 || true
}

# Try to open connections while slots are saturated — generates FATAL events.
# Produces a "hole" in the Connection Distribution chart: no new connections
# succeed during the plateau.
connection_storm_knock() {
    docker compose exec -e PGPASSWORD=app_pass -T webapp sh -c '
        for i in $(seq 1 8); do
            psql -h postgres -U app_user -d app_db -c "SELECT 1;" >/dev/null 2>&1 &
        done
        wait
    ' >/dev/null 2>&1 || true
    docker compose exec -e PGPASSWORD=batch_pass -T batch sh -c '
        for i in $(seq 1 8); do
            psql -h postgres -U batch -d app_db -c "SELECT 1;" >/dev/null 2>&1 &
        done
        wait
    ' >/dev/null 2>&1 || true
}

# Idle in transaction (common production problem)
idle_in_transaction() {
    log_info "  Idle in transaction session..."
    (
        exec_webapp app_db app_user webapp -c "
            BEGIN;
            SELECT * FROM users WHERE id = 1;
            SELECT pg_sleep(10);
            COMMIT;
        " >/dev/null
    ) &
}

# =============================================================================
# Error scenarios
# =============================================================================
generate_errors() {
    # FK violation
    exec_webapp app_db app_user webapp -c "
        INSERT INTO orders (user_id, amount) VALUES (99999, 100.00);
    " 2>&1 || true

    # Unique violation
    exec_webapp app_db app_user webapp -c "
        INSERT INTO users (username, email) VALUES ('john_doe', 'duplicate@test.com');
    " 2>&1 || true

    # Auth failure
    docker compose exec -T webapp psql -h postgres -U baduser -d app_db -c "SELECT 1" 2>&1 || true

    # Invalid database
    docker compose exec -T webapp psql -h postgres -U app_user -d nonexistent -c "SELECT 1" 2>&1 || true

    # Syntax error
    exec_webapp app_db app_user webapp -c "SELEC * FORM users;" 2>&1 || true

    # Division by zero
    exec_webapp app_db app_user webapp -c "SELECT 1/0;" 2>&1 || true

    # Undefined column
    exec_webapp app_db app_user webapp -c "SELECT nonexistent_col FROM users;" 2>&1 || true

    # Statement timeout (set per-session)
    exec_webapp app_db app_user webapp -c "
        SET statement_timeout = '100ms';
        SELECT pg_sleep(1);
    " 2>&1 || true
}

# Application-level warnings via PL/pgSQL RAISE WARNING
generate_warnings() {
    # Trigger warnings for non-existent orders
    for id in 99999 88888 77777; do
        exec_webapp app_db app_user webapp -c "SELECT check_order_integrity($id);" >/dev/null &
    done
    # Trigger warnings for high-amount orders (if any exist)
    exec_webapp app_db app_user webapp -c "
        INSERT INTO orders (user_id, amount, status) VALUES (1, 2500.00, 'pending');
        SELECT check_order_integrity(currval('orders_id_seq')::int);
    " >/dev/null &
    wait
}

# =============================================================================
# Lock scenarios
# =============================================================================
run_lock_contention() {
    # Row lock wait
    (
        exec_webapp app_db app_user webapp -c "
            BEGIN;
            UPDATE lock_test SET value = value + 1 WHERE id = 1;
            SELECT pg_sleep(3);
            COMMIT;
        "
    ) &
    sleep 0.5
    (
        exec_batch app_db batch batch_job -c "
            BEGIN;
            UPDATE lock_test SET value = value + 100 WHERE id = 1;
            COMMIT;
        "
    ) &
    wait
}

run_deadlock() {
    (
        exec_webapp app_db app_user webapp -c "
            BEGIN;
            UPDATE lock_test SET value = value + 1 WHERE id = 2;
            SELECT pg_sleep(1);
            UPDATE lock_test SET value = value + 1 WHERE id = 3;
            COMMIT;
        " 2>&1 || true
    ) &
    (
        exec_batch app_db batch batch_job -c "
            BEGIN;
            UPDATE lock_test SET value = value + 10 WHERE id = 3;
            SELECT pg_sleep(1);
            UPDATE lock_test SET value = value + 10 WHERE id = 2;
            COMMIT;
        " 2>&1 || true
    ) &
    wait
}

# Advisory lock contention
run_advisory_locks() {
    (
        exec_webapp app_db app_user webapp -c "
            SELECT pg_advisory_lock(42);
            SELECT pg_sleep(3);
            SELECT pg_advisory_unlock(42);
        " >/dev/null
    ) &
    sleep 0.5
    (
        exec_batch app_db batch batch_job -c "
            SELECT pg_advisory_lock(42);
            SELECT pg_advisory_unlock(42);
        " >/dev/null
    ) &
    wait
}

# =============================================================================
# Prepared statements & cursors
# =============================================================================
run_prepared_statements() {
    exec_webapp app_db app_user webapp -c "
        PREPARE get_user(int) AS SELECT * FROM users WHERE id = \$1;
        EXECUTE get_user(1);
        EXECUTE get_user(2);
        EXECUTE get_user(3);
        DEALLOCATE get_user;
    "

    exec_batch app_db batch batch_job -c "
        PREPARE insert_event(text, jsonb) AS
            INSERT INTO event_log (event_type, event_data) VALUES (\$1, \$2);
        EXECUTE insert_event('batch_start', '{\"job\": \"nightly\"}');
        EXECUTE insert_event('batch_progress', '{\"percent\": 50}');
        EXECUTE insert_event('batch_end', '{\"status\": \"success\"}');
        DEALLOCATE insert_event;
    "
}

run_cursors() {
    exec_batch app_db batch batch_cursor -c "
        BEGIN;
        DECLARE tx_cursor CURSOR FOR
            SELECT * FROM large_transactions ORDER BY created_at;
        FETCH 100 FROM tx_cursor;
        FETCH 100 FROM tx_cursor;
        FETCH 100 FROM tx_cursor;
        CLOSE tx_cursor;
        COMMIT;
    " >/dev/null
}

# =============================================================================
# WAL generation (triggers WAL-based checkpoints)
# =============================================================================
generate_wal_pressure() {
    log_info "  Generating WAL pressure..."
    exec_batch app_db batch batch_wal -c "
        INSERT INTO large_transactions (user_id, amount, status, description)
        SELECT
            (random()*10+1)::INTEGER,
            (random()*10000)::DECIMAL(15,2),
            'wal_test',
            repeat('WAL pressure test data to force checkpoint ', 10)
        FROM generate_series(1, 20000);
    "
    exec_batch app_db batch batch_wal -c "
        UPDATE large_transactions SET description = repeat('Updated WAL data ', 20)
        WHERE status = 'wal_test' AND id IN (
            SELECT id FROM large_transactions WHERE status = 'wal_test' LIMIT 5000
        );
    "
}

# =============================================================================
# Phase definitions (proportional to total duration)
# =============================================================================
# Phase 1 (0-10%):   Startup, populate, quiet
# Phase 2 (10-35%):  Normal traffic, ramp up
# Phase 3 (35-60%):  Peak: bursts, locks, errors, saturation
# Phase 4 (60-80%):  Batch: heavy queries, temp files, WAL pressure
# Phase 5 (80-95%):  Wind down, maintenance
# Phase 6 (95-100%): Final cleanup, checkpoint

run_tick() {
    local tick=$1
    local p1=$(percent 10) p2=$(percent 35) p3=$(percent 60)
    local p4=$(percent 80) p5=$(percent 95)

    # ---- Phase 1: Startup (0-10%) ----
    if [ $tick -eq 1 ]; then
        log_phase "Phase 1: Startup"
        batch_bloat_fill 20000
    fi
    if [ $tick -le $p1 ]; then
        webapp_quiet
        if [ $((tick % 3)) -eq 0 ]; then
            admin_monitoring
        fi
        return
    fi

    # ---- Phase 2: Normal traffic (10-35%) ----
    if [ $tick -eq $((p1 + 1)) ]; then
        log_phase "Phase 2: Normal traffic"
    fi
    if [ $tick -le $p2 ]; then
        webapp_normal
        webapp_with_spaces
        if [ $((tick % 4)) -eq 0 ]; then
            connection_burst 5
        fi
        if [ $((tick % 6)) -eq 0 ]; then
            batch_populate_event_log 2000
        fi
        if [ $((tick % 8)) -eq 0 ]; then
            admin_monitoring
            generate_warnings
        fi
        return
    fi

    # ---- Phase 3: Peak (35-60%) ----
    # Sub-phases:
    #   35-42%: normal peak traffic
    #   42-48%: storm ramp — progressively fill connection slots (3 ramp ticks)
    #   48-55%: storm plateau — all slots held, knocks rejected ("hole" in connections)
    #   55-60%: recovery
    local ramp_start=$(percent 42) storm_start=$(percent 48) storm_end=$(percent 55)
    if [ $tick -eq $((p2 + 1)) ]; then
        log_phase "Phase 3: Peak traffic"
    fi
    if [ $tick -le $p3 ]; then
        # Storm ramp: gradually fill connection slots over 3 ticks
        local ramp_ticks=$((storm_start - ramp_start))
        if [ $tick -eq $ramp_start ]; then
            local storm_seconds=$(( (storm_end - ramp_start) * TICK_SECONDS + 30 ))
            log_phase "Phase 3b: Connection storm ramp (hold ${storm_seconds}s)"
            connection_storm_ramp $storm_seconds 10
        elif [ $tick -gt $ramp_start ] && [ $tick -lt $storm_start ]; then
            local storm_seconds=$(( (storm_end - tick) * TICK_SECONDS + 30 ))
            connection_storm_ramp $storm_seconds 10
        fi

        # Storm plateau: all slots are full, every new connection is refused
        if [ $tick -eq $storm_start ]; then
            log_phase "Phase 3c: Connection storm plateau (knocks only)"
        fi
        if [ $tick -ge $storm_start ] && [ $tick -le $storm_end ]; then
            connection_storm_knock
            # No normal traffic — simulates the "hole" in connections
            return
        fi

        # During ramp, also run light normal traffic
        if [ $tick -ge $ramp_start ] && [ $tick -lt $storm_start ]; then
            webapp_quiet
            return
        fi

        # Normal peak traffic (before and after storm)
        webapp_burst $((RANDOM % 3 + 2))

        if [ $((tick % 2)) -eq 0 ]; then
            connection_burst 12
        fi
        if [ $((tick % 3)) -eq 0 ]; then
            generate_errors
        fi
        if [ $((tick % 4)) -eq 0 ]; then
            generate_warnings
        fi
        if [ $((tick % 5)) -eq 0 ]; then
            run_lock_contention
        fi
        if [ $tick -eq $((p2 + (storm_start - p2) / 2)) ]; then
            # Pre-storm: deadlock
            run_deadlock
        fi
        if [ $((tick % 7)) -eq 0 ]; then
            idle_in_transaction
        fi
        return
    fi

    # ---- Phase 4: Batch heavy (60-80%) ----
    if [ $tick -eq $((p3 + 1)) ]; then
        log_phase "Phase 4: Batch processing"
        # Delete tail of bloat_test (keep 5000) — autovacuum will truncate and reclaim pages
        batch_bloat_delete 5000
    fi
    if [ $tick -le $p4 ]; then
        webapp_normal

        if [ $tick -eq $((p3 + 1)) ]; then
            batch_long_query 15
        fi
        if [ $((tick % 2)) -eq 0 ]; then
            batch_tempfile_queries
        fi
        if [ $((tick % 3)) -eq 0 ]; then
            batch_bulk_update 3000
            batch_populate_event_log 3000
        fi
        if [ $((tick % 4)) -eq 0 ]; then
            batch_copy_load
            run_cursors
        fi
        if [ $((tick % 5)) -eq 0 ]; then
            generate_wal_pressure
        fi
        if [ $tick -eq $((p3 + (p4 - p3) / 2)) ]; then
            run_prepared_statements
            run_advisory_locks
        fi
        return
    fi

    # ---- Phase 5: Wind down & maintenance (80-95%) ----
    if [ $tick -eq $((p4 + 1)) ]; then
        log_phase "Phase 5: Wind down & maintenance"
    fi
    if [ $tick -le $p5 ]; then
        webapp_quiet
        if [ $((tick % 2)) -eq 0 ]; then
            webapp_normal
        fi
        if [ $tick -eq $((p4 + 1)) ]; then
            batch_bulk_delete 5000
        fi
        if [ $((tick % 3)) -eq 0 ]; then
            admin_check_bloat
        fi
        if [ $((tick % 4)) -eq 0 ]; then
            admin_vacuum_analyze "large_transactions"
        fi
        if [ $((tick % 5)) -eq 0 ]; then
            admin_vacuum_analyze "event_log"
            admin_vacuum_analyze "orders"
        fi
        if [ $tick -eq $((p4 + (p5 - p4) / 2)) ]; then
            admin_create_index
            admin_reindex
        fi
        return
    fi

    # ---- Phase 6: Final (95-100%) ----
    if [ $tick -eq $((p5 + 1)) ]; then
        log_phase "Phase 6: Final cleanup"
        admin_vacuum_analyze "large_transactions"
        admin_vacuum_analyze "event_log"
    fi
    webapp_quiet
    if [ $tick -eq $TOTAL_TICKS ]; then
        exec_admin postgres admin psql -c "CHECKPOINT;"
        log_info "Final checkpoint triggered"
    fi
}

# =============================================================================
# Collect logs
# =============================================================================
collect_logs() {
    log_info "Collecting logs..."
    mkdir -p "$OUTPUT_DIR"

    PG_CONTAINER=$(docker compose ps -q postgres)
    SYSLOG_CONTAINER=$(docker compose ps -q syslog)
    LOG_DIR="/var/lib/postgresql/data/log"

    docker exec "$PG_CONTAINER" cat "$LOG_DIR/postgresql" > "$OUTPUT_DIR/stderr.log" 2>/dev/null || \
        docker exec "$PG_CONTAINER" cat "$LOG_DIR/postgresql.log" > "$OUTPUT_DIR/stderr.log" 2>/dev/null || \
        log_warn "stderr log not found"

    docker exec "$PG_CONTAINER" cat "$LOG_DIR/postgresql.csv" > "$OUTPUT_DIR/csvlog.csv" 2>/dev/null || \
        log_warn "CSV log not found"

    docker exec "$PG_CONTAINER" cat "$LOG_DIR/postgresql.json" > "$OUTPUT_DIR/jsonlog.json" 2>/dev/null || \
        log_warn "JSON log not available (requires PostgreSQL 15+)"

    log_info "Collecting syslog files..."
    docker exec "$SYSLOG_CONTAINER" cat /var/log/postgres.log > "$OUTPUT_DIR/syslog.log" 2>/dev/null || \
        log_warn "syslog.log not found"
    docker exec "$SYSLOG_CONTAINER" cat /var/log/postgres_bsd.log > "$OUTPUT_DIR/syslog_bsd.log" 2>/dev/null || \
        log_warn "syslog_bsd.log not found"
    docker exec "$SYSLOG_CONTAINER" cat /var/log/postgres_rfc5424.log > "$OUTPUT_DIR/syslog_rfc5424.log" 2>/dev/null || \
        log_warn "syslog_rfc5424.log not found"

    log_info "Generated log files:"
    ls -lh "$OUTPUT_DIR"/*.{log,csv,json} 2>/dev/null || true
    echo ""
    wc -l "$OUTPUT_DIR"/* 2>/dev/null || true
    echo ""

    log_info "Content check:"
    for f in stderr.log; do
        local fp="$OUTPUT_DIR/$f"
        [ -f "$fp" ] || continue
        echo "  Temp files:    $(grep -c 'temporary file' "$fp" 2>/dev/null || echo 0)"
        echo "  Autovacuum:    $(grep -c 'automatic vacuum' "$fp" 2>/dev/null || echo 0)"
        echo "  Pages removed: $(grep 'pages:' "$fp" 2>/dev/null | sed -n 's/.*pages: \([0-9]*\) removed.*/\1/p' | awk '{s+=$1}END{print s+0}')"
        echo "  Auto-analyze:  $(grep -c 'automatic analyze' "$fp" 2>/dev/null || echo 0)"
        echo "  Checkpoints:   $(grep -c 'checkpoint complete' "$fp" 2>/dev/null || echo 0)"
        echo "  Lock waits:    $(grep -c 'still waiting' "$fp" 2>/dev/null || echo 0)"
        echo "  Deadlocks:     $(grep -c 'deadlock detected' "$fp" 2>/dev/null || echo 0)"
        echo "  FATAL:         $(grep -c 'FATAL:' "$fp" 2>/dev/null || echo 0)"
        echo "  ERROR:         $(grep -c 'ERROR:' "$fp" 2>/dev/null || echo 0)"
        echo "  WARNING:       $(grep -c 'WARNING:' "$fp" 2>/dev/null || echo 0)"
        echo "  Stmt timeout:  $(grep -c 'statement timeout' "$fp" 2>/dev/null || echo 0)"
        echo "  Too many cli:  $(grep -c 'too many clients\|remaining connection slots' "$fp" 2>/dev/null || echo 0)"
    done

    if [ -s "$OUTPUT_DIR/syslog.log" ]; then
        log_success "Syslog: $(wc -l < "$OUTPUT_DIR/syslog.log") lines"
    else
        log_warn "No syslog messages received"
    fi
}

# =============================================================================
# Main
# =============================================================================
main() {
    log_info "========================================"
    log_info "Fixture generation: ${TOTAL_MINUTES} min (${TOTAL_TICKS} ticks × ${TICK_SECONDS}s)"
    log_info "========================================"

    cd "$SCRIPT_DIR"

    log_info "Starting Docker containers..."
    docker compose down -v 2>/dev/null || true
    docker compose up -d

    wait_for_postgres

    log_info "Running database setup..."
    exec_postgres -f /dev/stdin < scenarios/00_setup.sql

    # Seed phase: run critical scenarios once to guarantee coverage
    log_phase "Seed: guaranteed scenarios for all sections"
    batch_populate_large_table 50000
    batch_populate_event_log 5000
    generate_errors
    generate_warnings
    run_lock_contention
    run_deadlock
    run_advisory_locks
    batch_tempfile_queries
    connection_saturate
    idle_in_transaction
    generate_wal_pressure
    run_prepared_statements
    run_cursors
    batch_copy_load
    webapp_with_spaces
    batch_long_query 10
    wait
    log_success "Seed phase complete"

    # Main loop
    for tick in $(seq 1 $TOTAL_TICKS); do
        local elapsed=$((tick * TICK_SECONDS / 60))
        log_info "--- Tick $tick/$TOTAL_TICKS (${elapsed}m/${TOTAL_MINUTES}m) ---"
        run_tick $tick
        sleep $TICK_SECONDS
    done

    # Wait for final autovacuum
    log_info "Waiting for final autovacuum cycles..."
    sleep 30

    exec_admin postgres admin psql -c "CHECKPOINT;"
    sleep 5

    collect_logs

    log_info "Stopping containers..."
    docker compose down -v

    log_success "========================================"
    log_success "Fixture generation complete!"
    log_success "Output: $OUTPUT_DIR"
    log_success "========================================"
}

main "$@"

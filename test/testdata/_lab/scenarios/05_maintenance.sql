-- =============================================================================
-- 05_maintenance.sql - Manual VACUUM and ANALYZE operations
-- =============================================================================
-- Target metrics:
-- - Manual VACUUM: 3
-- - Manual ANALYZE: 3
-- - EXPLAIN: 5 (EXPLAIN ANALYZE)
-- - COPY: 2 (TO and FROM)
--
-- Autovacuum (4) and auto-analyze (3) will be triggered automatically
-- by the activity in other scenarios combined with aggressive settings.
--
-- Run as admin on app_db

\connect app_db admin

-- =============================================================================
-- MANUAL VACUUM (3)
-- =============================================================================

-- Full vacuum on orders table (after many updates/deletes)
VACUUM orders;

-- Verbose vacuum on products
VACUUM VERBOSE products;

-- Vacuum analyze combined
VACUUM ANALYZE users;

-- =============================================================================
-- MANUAL ANALYZE (3)
-- =============================================================================

-- Analyze individual tables
ANALYZE orders;
ANALYZE order_items;
ANALYZE sessions;

-- =============================================================================
-- EXPLAIN ANALYZE (5)
-- =============================================================================

-- Simple query plan
EXPLAIN ANALYZE SELECT * FROM users WHERE id = 1;

-- Join query plan
EXPLAIN ANALYZE
SELECT u.username, o.amount
FROM users u
JOIN orders o ON u.id = o.user_id
WHERE o.status = 'pending';

-- Aggregation query plan
EXPLAIN ANALYZE
SELECT user_id, count(*), sum(amount)
FROM orders
GROUP BY user_id;

-- Subquery plan
EXPLAIN ANALYZE
SELECT * FROM products
WHERE id IN (SELECT DISTINCT product_id FROM order_items);

-- CTE query plan
EXPLAIN ANALYZE
WITH recent_orders AS (
    SELECT * FROM orders
    WHERE created_at > now() - interval '1 day'
)
SELECT u.username, ro.amount
FROM users u
JOIN recent_orders ro ON u.id = ro.user_id;

-- =============================================================================
-- COPY operations (2)
-- =============================================================================

-- COPY TO (export)
COPY (SELECT id, username, email FROM users) TO '/tmp/users_export.csv' WITH CSV HEADER;

-- COPY FROM (import) - create temp data first
\copy (SELECT 'import_user' || generate_series, 'import' || generate_series || '@example.com' FROM generate_series(1,5)) TO '/tmp/users_import.csv' WITH CSV;
-- Note: In actual execution, we'll use a simpler approach
-- The orchestration script will handle COPY operations

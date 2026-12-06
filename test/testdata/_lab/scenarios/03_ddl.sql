-- =============================================================================
-- 03_ddl.sql - DDL operations (CREATE, DROP, ALTER, TRUNCATE)
-- =============================================================================
-- Target metrics:
-- - CREATE: 8 (TABLE:3, INDEX:3, VIEW:1, FUNCTION:1)
-- - DROP: 4 (TABLE:2, INDEX:2)
-- - ALTER: 3 (ADD COLUMN, DROP COLUMN, RENAME)
-- - TRUNCATE: 2
--
-- Run as admin on app_db

\connect app_db admin

-- =============================================================================
-- CREATE TABLE (3)
-- =============================================================================

-- Temporary table for batch processing
CREATE TABLE batch_queue (
    id SERIAL PRIMARY KEY,
    task_type VARCHAR(50) NOT NULL,
    payload JSONB,
    status VARCHAR(20) DEFAULT 'pending',
    created_at TIMESTAMP DEFAULT NOW(),
    processed_at TIMESTAMP
);

-- Archive table for old orders
CREATE TABLE orders_archive (
    id INTEGER,
    user_id INTEGER,
    amount DECIMAL(10,2),
    status VARCHAR(20),
    created_at TIMESTAMP,
    archived_at TIMESTAMP DEFAULT NOW()
);

-- Temporary reporting table
CREATE TEMPORARY TABLE temp_report (
    metric_name VARCHAR(100),
    metric_value NUMERIC
);

-- =============================================================================
-- CREATE INDEX (3)
-- =============================================================================

-- Index for batch queue processing
CREATE INDEX idx_batch_queue_status ON batch_queue(status);

-- Composite index for order queries
CREATE INDEX idx_orders_user_status ON orders(user_id, status);

-- Partial index for active users
CREATE INDEX idx_users_active ON users(username) WHERE status = 'active';

-- =============================================================================
-- CREATE VIEW (1)
-- =============================================================================

CREATE VIEW v_order_summary AS
SELECT
    u.username,
    u.email,
    count(o.id) as order_count,
    COALESCE(sum(o.amount), 0) as total_spent,
    max(o.created_at) as last_order
FROM users u
LEFT JOIN orders o ON u.id = o.user_id
GROUP BY u.id, u.username, u.email;

-- =============================================================================
-- CREATE FUNCTION (1)
-- =============================================================================

CREATE OR REPLACE FUNCTION get_user_order_total(p_user_id INTEGER)
RETURNS DECIMAL AS $$
DECLARE
    v_total DECIMAL;
BEGIN
    SELECT COALESCE(sum(amount), 0) INTO v_total
    FROM orders
    WHERE user_id = p_user_id;
    RETURN v_total;
END;
$$ LANGUAGE plpgsql;

-- =============================================================================
-- ALTER TABLE (3)
-- =============================================================================

-- ADD COLUMN
ALTER TABLE users ADD COLUMN last_login TIMESTAMP;

-- DROP COLUMN (add it first to have something to drop)
ALTER TABLE batch_queue ADD COLUMN temp_field VARCHAR(50);
ALTER TABLE batch_queue DROP COLUMN temp_field;

-- RENAME COLUMN
ALTER TABLE orders_archive RENAME COLUMN archived_at TO archive_timestamp;

-- =============================================================================
-- TRUNCATE (2)
-- =============================================================================

-- Truncate temporary tables
TRUNCATE TABLE batch_queue;
TRUNCATE TABLE orders_archive;

-- =============================================================================
-- DROP INDEX (2)
-- =============================================================================

DROP INDEX idx_batch_queue_status;
DROP INDEX idx_orders_user_status;

-- =============================================================================
-- DROP TABLE (2)
-- =============================================================================

DROP TABLE batch_queue;
DROP TABLE orders_archive;

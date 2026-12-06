-- =============================================================================
-- 09_prepared.sql - Prepared statements (PREPARE, EXECUTE, DEALLOCATE)
-- =============================================================================
-- Target metrics:
-- - PREPARE: 6
-- - EXECUTE: 12 (~2 per PREPARE)
-- - DEALLOCATE: 4
--
-- Run as app_user on app_db

\connect app_db app_user

-- =============================================================================
-- PREPARED STATEMENT 1: Simple SELECT with parameter
-- =============================================================================

PREPARE get_user_by_id (INTEGER) AS
SELECT id, username, email, created_at, status
FROM users
WHERE id = $1;

EXECUTE get_user_by_id(1);
EXECUTE get_user_by_id(2);
EXECUTE get_user_by_id(3);

-- =============================================================================
-- PREPARED STATEMENT 2: SELECT with multiple parameters
-- =============================================================================

PREPARE get_orders_by_status_user (VARCHAR, INTEGER) AS
SELECT id, user_id, amount, status, created_at
FROM orders
WHERE status = $1 AND user_id = $2;

EXECUTE get_orders_by_status_user('pending', 1);
EXECUTE get_orders_by_status_user('completed', 1);
EXECUTE get_orders_by_status_user('pending', 2);

-- =============================================================================
-- PREPARED STATEMENT 3: INSERT with parameters
-- =============================================================================

PREPARE insert_order (INTEGER, DECIMAL, VARCHAR) AS
INSERT INTO orders (user_id, amount, status)
VALUES ($1, $2, $3)
RETURNING id;

EXECUTE insert_order(1, 299.99, 'pending');
EXECUTE insert_order(2, 399.99, 'pending');

-- =============================================================================
-- PREPARED STATEMENT 4: UPDATE with parameters
-- =============================================================================

PREPARE update_order_status (VARCHAR, INTEGER) AS
UPDATE orders
SET status = $1
WHERE id = $2;

EXECUTE update_order_status('processing', 1);
EXECUTE update_order_status('shipped', 2);

-- =============================================================================
-- PREPARED STATEMENT 5: Complex query with JOIN
-- =============================================================================

PREPARE get_user_order_summary (INTEGER) AS
SELECT u.username, u.email,
       count(o.id) as order_count,
       COALESCE(sum(o.amount), 0) as total_spent
FROM users u
LEFT JOIN orders o ON u.id = o.user_id
WHERE u.id = $1
GROUP BY u.id, u.username, u.email;

EXECUTE get_user_order_summary(1);
EXECUTE get_user_order_summary(2);

-- =============================================================================
-- PREPARED STATEMENT 6: Aggregate query
-- =============================================================================

PREPARE get_status_stats AS
SELECT status, count(*) as count, sum(amount) as total
FROM orders
GROUP BY status
ORDER BY count DESC;

EXECUTE get_status_stats;

-- =============================================================================
-- DEALLOCATE (4 - not all prepared statements)
-- =============================================================================

DEALLOCATE get_user_by_id;
DEALLOCATE get_orders_by_status_user;
DEALLOCATE insert_order;
DEALLOCATE update_order_status;

-- Note: get_user_order_summary and get_status_stats are NOT deallocated
-- (they will be cleaned up on connection close)

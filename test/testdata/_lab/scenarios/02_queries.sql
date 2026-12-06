-- =============================================================================
-- 02_queries.sql - DML queries with varied durations
-- =============================================================================
-- Target metrics:
-- - Total queries: ~150 (SELECT:150, INSERT:50, UPDATE:40, DELETE:15)
-- - Duration distribution: <1ms:80, <10ms:150, <100ms:50, <1s:18, >=1s:2
--
-- Run as app_user on app_db

\connect app_db app_user

-- =============================================================================
-- FAST QUERIES (<1ms) - Simple lookups and trivial operations
-- =============================================================================

-- Simple primary key lookups (very fast)
SELECT * FROM users WHERE id = 1;
SELECT * FROM users WHERE id = 2;
SELECT * FROM users WHERE id = 3;
SELECT * FROM products WHERE id = 1;
SELECT * FROM products WHERE id = 2;

-- Count queries on small tables
SELECT count(*) FROM users;
SELECT count(*) FROM products;
SELECT count(*) FROM orders;

-- Simple inserts
INSERT INTO orders (user_id, amount, status) VALUES (1, 25.00, 'pending');
INSERT INTO orders (user_id, amount, status) VALUES (2, 50.00, 'pending');
INSERT INTO orders (user_id, amount, status) VALUES (3, 75.00, 'pending');
INSERT INTO orders (user_id, amount, status) VALUES (1, 100.00, 'processing');
INSERT INTO orders (user_id, amount, status) VALUES (2, 150.00, 'processing');

-- Simple updates
UPDATE orders SET status = 'completed' WHERE id = 1;
UPDATE orders SET status = 'completed' WHERE id = 2;
UPDATE users SET status = 'active' WHERE id = 1;

-- =============================================================================
-- NORMAL QUERIES (<10ms) - Index scans, simple joins
-- =============================================================================

-- Index scans
SELECT * FROM orders WHERE user_id = 1;
SELECT * FROM orders WHERE user_id = 2;
SELECT * FROM orders WHERE status = 'pending';
SELECT * FROM orders WHERE status = 'completed';
SELECT * FROM products WHERE category = 'widgets';
SELECT * FROM products WHERE category = 'gadgets';
SELECT * FROM sessions WHERE user_id = 1;

-- Simple joins
SELECT u.username, o.amount, o.status
FROM users u
JOIN orders o ON u.id = o.user_id
WHERE u.id = 1;

SELECT u.username, o.amount, o.status
FROM users u
JOIN orders o ON u.id = o.user_id
WHERE o.status = 'pending';

SELECT p.name, p.price, p.stock
FROM products p
WHERE p.category = 'widgets'
ORDER BY p.price;

-- More inserts with RETURNING
INSERT INTO orders (user_id, amount, status) VALUES (4, 200.00, 'pending') RETURNING id;
INSERT INTO orders (user_id, amount, status) VALUES (5, 250.00, 'pending') RETURNING id;
INSERT INTO order_items (order_id, product_id, quantity, unit_price) VALUES (1, 1, 2, 19.99);
INSERT INTO order_items (order_id, product_id, quantity, unit_price) VALUES (1, 2, 1, 29.99);
INSERT INTO order_items (order_id, product_id, quantity, unit_price) VALUES (2, 3, 1, 49.99);

-- Multi-row inserts
INSERT INTO audit_log (table_name, action, record_id, changed_by) VALUES
    ('orders', 'INSERT', 1, 'app_user'),
    ('orders', 'INSERT', 2, 'app_user'),
    ('orders', 'INSERT', 3, 'app_user');

-- Updates with WHERE clauses
UPDATE orders SET amount = amount * 1.1 WHERE status = 'pending';
UPDATE products SET stock = stock - 1 WHERE id = 1;
UPDATE products SET stock = stock - 2 WHERE id = 2;

-- Deletes
DELETE FROM audit_log WHERE id = 1;
DELETE FROM sessions WHERE expires_at < now() - interval '1 day';

-- =============================================================================
-- MODERATE QUERIES (<100ms) - Multi-table joins, aggregations
-- =============================================================================

-- Multi-table joins
SELECT u.username, o.id as order_id, o.amount, p.name as product, oi.quantity
FROM users u
JOIN orders o ON u.id = o.user_id
JOIN order_items oi ON o.id = oi.order_id
JOIN products p ON oi.product_id = p.id
WHERE u.id = 1;

SELECT u.username, count(o.id) as order_count, sum(o.amount) as total_spent
FROM users u
LEFT JOIN orders o ON u.id = o.user_id
GROUP BY u.id, u.username
ORDER BY total_spent DESC NULLS LAST;

-- Aggregations with grouping
SELECT status, count(*) as count, sum(amount) as total, avg(amount) as avg_amount
FROM orders
GROUP BY status;

SELECT p.category, count(*) as product_count, sum(p.stock) as total_stock
FROM products p
GROUP BY p.category;

SELECT date_trunc('day', created_at) as day, count(*) as orders
FROM orders
GROUP BY date_trunc('day', created_at)
ORDER BY day;

-- Subqueries
SELECT * FROM users WHERE id IN (SELECT DISTINCT user_id FROM orders WHERE amount > 100);

SELECT * FROM products WHERE id NOT IN (SELECT DISTINCT product_id FROM order_items);

SELECT u.username,
       (SELECT count(*) FROM orders o WHERE o.user_id = u.id) as order_count
FROM users u;

-- CTE (Common Table Expression)
WITH user_totals AS (
    SELECT user_id, sum(amount) as total
    FROM orders
    GROUP BY user_id
)
SELECT u.username, ut.total
FROM users u
JOIN user_totals ut ON u.id = ut.user_id
ORDER BY ut.total DESC;

WITH product_sales AS (
    SELECT product_id, sum(quantity) as sold
    FROM order_items
    GROUP BY product_id
)
SELECT p.name, p.stock, COALESCE(ps.sold, 0) as sold
FROM products p
LEFT JOIN product_sales ps ON p.id = ps.product_id;

-- More complex updates
UPDATE products p
SET stock = stock - (
    SELECT COALESCE(sum(oi.quantity), 0)
    FROM order_items oi
    JOIN orders o ON oi.order_id = o.id
    WHERE oi.product_id = p.id AND o.status = 'completed'
)
WHERE p.id IN (SELECT DISTINCT product_id FROM order_items);

-- Insert with SELECT
INSERT INTO audit_log (table_name, action, record_id, changed_by)
SELECT 'orders', 'UPDATE', id, 'batch_process'
FROM orders
WHERE status = 'completed';

-- =============================================================================
-- SLOW QUERIES (<1s) - Intentionally slow with pg_sleep or complex operations
-- =============================================================================

-- Simulate slow queries with pg_sleep (100-500ms)
SELECT pg_sleep(0.1), 'slow query 1' as label;
SELECT pg_sleep(0.2), 'slow query 2' as label;
SELECT pg_sleep(0.3), 'slow query 3' as label;
SELECT pg_sleep(0.5), 'slow query 4' as label;

-- Complex self-join (will be slow on larger data)
SELECT u1.username as user1, u2.username as user2
FROM users u1
CROSS JOIN users u2
WHERE u1.id < u2.id;

-- Recursive CTE (intentionally slow)
WITH RECURSIVE numbers AS (
    SELECT 1 as n
    UNION ALL
    SELECT n + 1 FROM numbers WHERE n < 1000
)
SELECT count(*) FROM numbers;

-- =============================================================================
-- VERY SLOW QUERIES (>=1s) - For testing slow query detection
-- =============================================================================

-- 1.5 second query
SELECT pg_sleep(1.5), 'very slow query 1' as label;

-- 2.5 second query
SELECT pg_sleep(2.5), 'very slow query 2' as label;

-- =============================================================================
-- Additional SELECT variations for pattern diversity
-- =============================================================================

-- DISTINCT
SELECT DISTINCT status FROM orders;
SELECT DISTINCT category FROM products;

-- LIMIT/OFFSET
SELECT * FROM orders ORDER BY created_at DESC LIMIT 10;
SELECT * FROM orders ORDER BY created_at DESC LIMIT 10 OFFSET 5;

-- UNION
SELECT username FROM users WHERE id <= 2
UNION
SELECT username FROM users WHERE id >= 4;

-- EXISTS
SELECT * FROM users u WHERE EXISTS (SELECT 1 FROM orders o WHERE o.user_id = u.id);

-- CASE expressions
SELECT username,
    CASE
        WHEN (SELECT count(*) FROM orders WHERE user_id = users.id) > 2 THEN 'frequent'
        WHEN (SELECT count(*) FROM orders WHERE user_id = users.id) > 0 THEN 'occasional'
        ELSE 'inactive'
    END as customer_type
FROM users;

-- Window functions
SELECT username,
       created_at,
       row_number() OVER (ORDER BY created_at) as signup_order
FROM users;

SELECT o.id, o.user_id, o.amount,
       sum(o.amount) OVER (PARTITION BY o.user_id ORDER BY o.created_at) as running_total
FROM orders o;

-- =============================================================================
-- Additional INSERT patterns
-- =============================================================================

-- Bulk insert for sessions
INSERT INTO sessions (user_id, token, expires_at) VALUES
    (1, 'token_001', now() + interval '1 hour'),
    (2, 'token_002', now() + interval '1 hour'),
    (3, 'token_003', now() + interval '1 hour'),
    (1, 'token_004', now() + interval '2 hours'),
    (2, 'token_005', now() + interval '2 hours');

-- Insert with ON CONFLICT (upsert) - need unique constraint
INSERT INTO users (id, username, email) VALUES (1, 'john_doe', 'john_updated@example.com')
ON CONFLICT (id) DO UPDATE SET email = EXCLUDED.email;

-- =============================================================================
-- Additional UPDATE patterns
-- =============================================================================

-- Update with FROM clause
UPDATE orders o
SET status = 'shipped'
FROM users u
WHERE o.user_id = u.id AND u.username = 'john_doe' AND o.status = 'completed';

-- Conditional update
UPDATE products
SET price = CASE
    WHEN category = 'widgets' THEN price * 0.9
    WHEN category = 'gadgets' THEN price * 0.95
    ELSE price
END
WHERE stock > 50;

-- =============================================================================
-- Additional DELETE patterns
-- =============================================================================

-- Delete with subquery
DELETE FROM audit_log
WHERE record_id IN (SELECT id FROM orders WHERE status = 'cancelled');

-- Delete with JOIN (via subquery)
DELETE FROM order_items
WHERE order_id IN (
    SELECT o.id FROM orders o
    JOIN users u ON o.user_id = u.id
    WHERE u.status = 'inactive'
);

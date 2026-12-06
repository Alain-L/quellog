-- =============================================================================
-- 04_transactions.sql - Transaction control (BEGIN, COMMIT, ROLLBACK, SAVEPOINT)
-- =============================================================================
-- Target metrics:
-- - BEGIN: 15
-- - COMMIT: 12
-- - ROLLBACK: 3
-- - SAVEPOINT: 5 (nested transactions)
--
-- Run as app_user on app_db

\connect app_db app_user

-- =============================================================================
-- SIMPLE TRANSACTIONS (BEGIN + COMMIT) - 8 transactions
-- =============================================================================

-- Transaction 1: Simple insert
BEGIN;
INSERT INTO orders (user_id, amount, status) VALUES (1, 99.99, 'pending');
COMMIT;

-- Transaction 2: Multiple inserts
BEGIN;
INSERT INTO orders (user_id, amount, status) VALUES (2, 149.99, 'pending');
INSERT INTO order_items (order_id, product_id, quantity, unit_price)
VALUES ((SELECT max(id) FROM orders), 1, 2, 19.99);
COMMIT;

-- Transaction 3: Update operation
BEGIN;
UPDATE orders SET status = 'processing' WHERE status = 'pending' AND user_id = 1;
COMMIT;

-- Transaction 4: Delete operation
BEGIN;
DELETE FROM sessions WHERE expires_at < now();
COMMIT;

-- Transaction 5: Mixed operations
BEGIN;
INSERT INTO users (username, email) VALUES ('temp_user', 'temp@example.com');
UPDATE products SET stock = stock + 10 WHERE category = 'widgets';
COMMIT;

-- Transaction 6: Read-only transaction pattern
BEGIN;
SELECT * FROM orders WHERE user_id = 1;
SELECT sum(amount) FROM orders WHERE user_id = 1;
COMMIT;

-- Transaction 7: Batch audit logging
BEGIN;
INSERT INTO audit_log (table_name, action, record_id, changed_by) VALUES
    ('orders', 'INSERT', 100, 'app_user'),
    ('orders', 'UPDATE', 101, 'app_user');
COMMIT;

-- Transaction 8: Complex update
BEGIN;
UPDATE orders o
SET amount = amount * 1.05
WHERE o.id IN (SELECT id FROM orders WHERE status = 'pending' LIMIT 5);
COMMIT;

-- =============================================================================
-- ROLLBACK TRANSACTIONS - 3 transactions
-- =============================================================================

-- Transaction 9: Rollback after insert (simulating validation failure)
BEGIN;
INSERT INTO orders (user_id, amount, status) VALUES (999, 50.00, 'pending');
-- Simulate error: user doesn't exist, rollback
ROLLBACK;

-- Transaction 10: Rollback after update (simulating business rule violation)
BEGIN;
UPDATE products SET price = -10.00 WHERE id = 1;
-- Negative price not allowed, rollback
ROLLBACK;

-- Transaction 11: Rollback after multiple operations
BEGIN;
INSERT INTO users (username, email) VALUES ('will_rollback', 'rollback@example.com');
INSERT INTO orders (user_id, amount) VALUES ((SELECT id FROM users WHERE username = 'will_rollback'), 100);
-- Decision to not proceed
ROLLBACK;

-- =============================================================================
-- NESTED TRANSACTIONS WITH SAVEPOINTS - 4 transactions, 5 savepoints
-- =============================================================================

-- Transaction 12: Single savepoint with rollback to savepoint
BEGIN;
INSERT INTO orders (user_id, amount, status) VALUES (1, 200.00, 'pending');
SAVEPOINT sp1;
INSERT INTO order_items (order_id, product_id, quantity, unit_price)
VALUES ((SELECT max(id) FROM orders), 1, 10, 19.99);
-- Oops, wrong quantity, rollback to savepoint
ROLLBACK TO SAVEPOINT sp1;
-- Correct insert
INSERT INTO order_items (order_id, product_id, quantity, unit_price)
VALUES ((SELECT max(id) FROM orders), 1, 1, 19.99);
COMMIT;

-- Transaction 13: Multiple savepoints
BEGIN;
INSERT INTO audit_log (table_name, action, record_id, changed_by)
VALUES ('batch', 'START', 0, 'batch_process');
SAVEPOINT batch_sp1;
UPDATE products SET stock = stock - 5 WHERE id = 1;
SAVEPOINT batch_sp2;
UPDATE products SET stock = stock - 5 WHERE id = 2;
-- All good, commit
COMMIT;

-- Transaction 14: Savepoint with partial rollback
BEGIN;
SAVEPOINT outer_sp;
INSERT INTO users (username, email) VALUES ('savepoint_test1', 'sp1@example.com');
SAVEPOINT inner_sp;
INSERT INTO users (username, email) VALUES ('savepoint_test2', 'sp2@example.com');
-- Rollback inner only
ROLLBACK TO SAVEPOINT inner_sp;
-- Keep outer insert
COMMIT;

-- Transaction 15: Release savepoint
BEGIN;
INSERT INTO orders (user_id, amount, status) VALUES (3, 75.00, 'pending');
SAVEPOINT release_me;
INSERT INTO order_items (order_id, product_id, quantity, unit_price)
VALUES ((SELECT max(id) FROM orders), 2, 1, 29.99);
RELEASE SAVEPOINT release_me;
COMMIT;

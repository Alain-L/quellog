-- =============================================================================
-- 07_locks.sql - Lock waits and deadlocks
-- =============================================================================
-- Target metrics:
-- - Lock waits: 8 ("still waiting for")
-- - Locks acquired: 6 ("acquired after waiting")
-- - Deadlocks: 2 ("deadlock detected")
--
-- NOTE: This scenario requires concurrent connections.
-- The generate_fixtures.sh script will orchestrate the concurrent execution.
-- This file defines the SQL for each "actor" in the lock scenarios.
--
-- Run as app_user on app_db

\connect app_db app_user

-- =============================================================================
-- SETUP: Create table for lock testing
-- =============================================================================

CREATE TABLE lock_test (
    id INTEGER PRIMARY KEY,
    value INTEGER,
    updated_at TIMESTAMP DEFAULT NOW()
);

INSERT INTO lock_test VALUES (1, 100), (2, 200), (3, 300), (4, 400);

-- =============================================================================
-- LOCK SCENARIO 1: Simple row lock wait (Actor A holds, Actor B waits)
-- =============================================================================
-- Actor A:
--   BEGIN;
--   UPDATE lock_test SET value = value + 1 WHERE id = 1;
--   SELECT pg_sleep(3);  -- Hold lock for 3 seconds
--   COMMIT;
--
-- Actor B (starts 0.5s after A):
--   BEGIN;
--   UPDATE lock_test SET value = value + 10 WHERE id = 1;  -- Will wait
--   COMMIT;
--
-- Expected: B logs "still waiting", then "acquired after waiting"

-- =============================================================================
-- LOCK SCENARIO 2: Multiple waiters on same row
-- =============================================================================
-- Actor A:
--   BEGIN;
--   UPDATE lock_test SET value = value + 1 WHERE id = 2;
--   SELECT pg_sleep(4);
--   COMMIT;
--
-- Actor B (starts 0.5s after A):
--   BEGIN;
--   UPDATE lock_test SET value = value + 10 WHERE id = 2;  -- Will wait
--   COMMIT;
--
-- Actor C (starts 1s after A):
--   BEGIN;
--   UPDATE lock_test SET value = value + 100 WHERE id = 2;  -- Will wait
--   COMMIT;
--
-- Expected: B and C both log "still waiting", then both "acquired after waiting"

-- =============================================================================
-- LOCK SCENARIO 3: Table lock wait
-- =============================================================================
-- Actor A:
--   BEGIN;
--   LOCK TABLE lock_test IN EXCLUSIVE MODE;
--   SELECT pg_sleep(2);
--   COMMIT;
--
-- Actor B (starts 0.5s after A):
--   BEGIN;
--   SELECT * FROM lock_test FOR UPDATE;  -- Will wait for table lock
--   COMMIT;
--
-- Expected: B logs "still waiting", then "acquired after waiting"

-- =============================================================================
-- DEADLOCK SCENARIO 1: Classic two-transaction deadlock
-- =============================================================================
-- Actor A:
--   BEGIN;
--   UPDATE lock_test SET value = value + 1 WHERE id = 3;  -- Lock row 3
--   SELECT pg_sleep(1);
--   UPDATE lock_test SET value = value + 1 WHERE id = 4;  -- Try to lock row 4 (B has it)
--   COMMIT;
--
-- Actor B:
--   BEGIN;
--   UPDATE lock_test SET value = value + 10 WHERE id = 4;  -- Lock row 4
--   SELECT pg_sleep(1);
--   UPDATE lock_test SET value = value + 10 WHERE id = 3;  -- Try to lock row 3 (A has it)
--   COMMIT;
--
-- Expected: One transaction aborted with "deadlock detected"

-- =============================================================================
-- DEADLOCK SCENARIO 2: Three-way deadlock (A->B->C->A)
-- =============================================================================
-- Create more rows for this scenario
INSERT INTO lock_test VALUES (5, 500), (6, 600), (7, 700);

-- Actor A:
--   BEGIN;
--   UPDATE lock_test SET value = value + 1 WHERE id = 5;  -- Lock row 5
--   SELECT pg_sleep(0.5);
--   UPDATE lock_test SET value = value + 1 WHERE id = 6;  -- Wait for B's lock on 6
--   COMMIT;
--
-- Actor B:
--   BEGIN;
--   UPDATE lock_test SET value = value + 10 WHERE id = 6;  -- Lock row 6
--   SELECT pg_sleep(0.5);
--   UPDATE lock_test SET value = value + 10 WHERE id = 7;  -- Wait for C's lock on 7
--   COMMIT;
--
-- Actor C:
--   BEGIN;
--   UPDATE lock_test SET value = value + 100 WHERE id = 7;  -- Lock row 7
--   SELECT pg_sleep(0.5);
--   UPDATE lock_test SET value = value + 100 WHERE id = 5;  -- Wait for A's lock on 5 -> DEADLOCK
--   COMMIT;
--
-- Expected: One transaction aborted with "deadlock detected"

-- =============================================================================
-- LOCK SCENARIO 4: Advisory lock wait
-- =============================================================================
-- Actor A:
--   SELECT pg_advisory_lock(12345);
--   SELECT pg_sleep(2);
--   SELECT pg_advisory_unlock(12345);
--
-- Actor B (starts 0.5s after A):
--   SELECT pg_advisory_lock(12345);  -- Will wait
--   SELECT pg_advisory_unlock(12345);
--
-- Expected: B logs "still waiting", then "acquired after waiting"

-- =============================================================================
-- CLEANUP (run after all scenarios complete)
-- =============================================================================
-- DROP TABLE lock_test;

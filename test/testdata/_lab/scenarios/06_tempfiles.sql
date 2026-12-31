-- =============================================================================
-- 06_tempfiles.sql - Queries that exceed work_mem and create temp files
-- =============================================================================
-- Target metrics:
-- - Temp file events: 4
-- - Total temp file size: ~100 MB
-- - Distinct queries: 3 (one query executed twice)
--
-- With work_mem = 1MB, we need queries that sort/hash more than 1MB of data
-- Run as app_user on app_db

\connect app_db app_user

-- =============================================================================
-- SETUP: Create a large table to work with
-- =============================================================================

-- Create a table with enough rows to exceed work_mem during sorting
CREATE TABLE large_data (
    id SERIAL PRIMARY KEY,
    value1 INTEGER,
    value2 INTEGER,
    value3 INTEGER,
    text_data VARCHAR(200),
    created_at TIMESTAMP DEFAULT NOW()
);

-- Insert ~100k rows (each row ~250 bytes, total ~25MB)
INSERT INTO large_data (value1, value2, value3, text_data)
SELECT
    (random() * 1000000)::INTEGER,
    (random() * 1000000)::INTEGER,
    (random() * 1000000)::INTEGER,
    repeat('x', 150) || (random() * 100)::INTEGER::TEXT
FROM generate_series(1, 100000);

-- =============================================================================
-- TEMP FILE QUERY 1: Large sort operation
-- =============================================================================
-- Sorting 100k rows with ~25MB of data will exceed 1MB work_mem
SELECT * FROM large_data ORDER BY value1, value2, value3;

-- =============================================================================
-- TEMP FILE QUERY 2: Hash aggregate on large dataset
-- =============================================================================
-- Group by with many distinct values forces hash table spill
SELECT value1, count(*), avg(value2), sum(value3)
FROM large_data
GROUP BY value1
ORDER BY count(*) DESC;

-- =============================================================================
-- TEMP FILE QUERY 3: Large hash join (executed twice)
-- =============================================================================
-- Self-join creates large intermediate result
SELECT a.id, a.value1, b.value2
FROM large_data a
JOIN large_data b ON a.value1 = b.value2
LIMIT 1000;

-- Execute the same query again (for "distinct queries" count)
SELECT a.id, a.value1, b.value2
FROM large_data a
JOIN large_data b ON a.value1 = b.value2
LIMIT 1000;

-- =============================================================================
-- CLEANUP
-- =============================================================================
DROP TABLE large_data;

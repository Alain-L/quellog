-- =============================================================================
-- 01_connections.sql - Connection and disconnection patterns
-- =============================================================================
-- Target metrics:
-- - Connections: 25
-- - Disconnections: 23 (2 sessions stay open)
-- - Users: 5 (app_user:12, admin:5, readonly:4, batch:3, analyst:1)
-- - Databases: 3 (app_db:15, analytics:7, postgres:3)
-- - Applications: 6 (webapp:8, psql:6, pgadmin:4, batch_job:3, metabase:2, pg_dump:2)
-- - Hosts: 4 (192.168.1.x:10, 10.0.0.x:8, 172.16.x.x:5, localhost:2)
--
-- NOTE: This script is run by the orchestration script using psql with different
-- connection parameters to simulate various users, apps, and hosts.
-- The actual connection/disconnection logging happens at psql connect/disconnect.
--
-- This file contains the queries that will be executed during each connection.
-- The generate_fixtures.sh script handles the connection matrix.

-- =============================================================================
-- Simple queries to execute during connections
-- These are lightweight queries that just verify the connection works
-- =============================================================================

-- For app_user connections (12 total)
-- Will be called from webapp (8) and batch_job (3) and psql (1)
SELECT 1 AS connection_test;
SELECT current_user, current_database();

-- For admin connections (5 total)
-- Will be called from psql (3) and pgadmin (2)
SELECT pg_is_in_recovery();
SELECT count(*) FROM pg_stat_activity;

-- For readonly connections (4 total)
-- Will be called from metabase (2) and pgadmin (2)
SELECT version();
SELECT now();

-- For batch connections (3 total)
-- Will be called from batch_job (3)
SELECT pg_backend_pid();

-- For analyst connections (1 total)
-- Will be called from psql (1)
SELECT current_setting('work_mem');

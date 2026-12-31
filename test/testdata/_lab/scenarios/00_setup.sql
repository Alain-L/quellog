-- =============================================================================
-- 00_setup.sql - Create users, databases, and schema with large tables
-- =============================================================================
-- This script sets up the test environment with:
-- - 5 users: app_user, admin, readonly, batch, analyst
-- - 3 databases: app_db, analytics, postgres
-- - Large tables to generate temp files and autovacuum activity
--
-- Run as postgres superuser

-- =============================================================================
-- CREATE USERS
-- =============================================================================
CREATE USER app_user WITH PASSWORD 'app_pass';
CREATE USER admin WITH PASSWORD 'admin_pass' SUPERUSER;
CREATE USER readonly WITH PASSWORD 'readonly_pass';
CREATE USER batch WITH PASSWORD 'batch_pass';
CREATE USER analyst WITH PASSWORD 'analyst_pass';

-- =============================================================================
-- CREATE DATABASES
-- =============================================================================
CREATE DATABASE app_db OWNER app_user;
CREATE DATABASE analytics OWNER analyst;

-- =============================================================================
-- GRANT PERMISSIONS
-- =============================================================================
GRANT CONNECT ON DATABASE app_db TO app_user, admin, readonly, batch;
GRANT CONNECT ON DATABASE analytics TO analyst, admin, readonly;

-- =============================================================================
-- SETUP app_db SCHEMA
-- =============================================================================
\connect app_db

-- Main application tables
CREATE TABLE users (
    id SERIAL PRIMARY KEY,
    username VARCHAR(50) NOT NULL UNIQUE,
    email VARCHAR(100) NOT NULL,
    created_at TIMESTAMP DEFAULT NOW(),
    last_login TIMESTAMP,
    status VARCHAR(20) DEFAULT 'active',
    profile_data TEXT
);

CREATE TABLE orders (
    id SERIAL PRIMARY KEY,
    user_id INTEGER REFERENCES users(id),
    amount DECIMAL(10,2) NOT NULL,
    status VARCHAR(20) DEFAULT 'pending',
    created_at TIMESTAMP DEFAULT NOW(),
    updated_at TIMESTAMP,
    notes TEXT
);

CREATE TABLE products (
    id SERIAL PRIMARY KEY,
    name VARCHAR(100) NOT NULL,
    description TEXT,
    price DECIMAL(10,2) NOT NULL,
    stock INTEGER DEFAULT 0,
    category VARCHAR(50)
);

CREATE TABLE order_items (
    id SERIAL PRIMARY KEY,
    order_id INTEGER REFERENCES orders(id) ON DELETE CASCADE,
    product_id INTEGER REFERENCES products(id),
    quantity INTEGER NOT NULL,
    unit_price DECIMAL(10,2) NOT NULL
);

CREATE TABLE sessions (
    id SERIAL PRIMARY KEY,
    user_id INTEGER REFERENCES users(id),
    token VARCHAR(100) NOT NULL,
    ip_address INET,
    user_agent TEXT,
    created_at TIMESTAMP DEFAULT NOW(),
    expires_at TIMESTAMP,
    is_active BOOLEAN DEFAULT true
);

CREATE TABLE audit_log (
    id SERIAL PRIMARY KEY,
    table_name VARCHAR(50),
    action VARCHAR(10),
    record_id INTEGER,
    old_data JSONB,
    new_data JSONB,
    changed_at TIMESTAMP DEFAULT NOW(),
    changed_by VARCHAR(50)
);

-- Large table for temp file generation (will be populated by batch)
CREATE TABLE large_transactions (
    id SERIAL PRIMARY KEY,
    transaction_id UUID DEFAULT gen_random_uuid(),
    user_id INTEGER,
    amount DECIMAL(15,2),
    currency VARCHAR(3) DEFAULT 'USD',
    status VARCHAR(20),
    metadata JSONB,
    description TEXT,
    created_at TIMESTAMP DEFAULT NOW(),
    processed_at TIMESTAMP
);

-- Table for bulk operations and autovacuum testing
CREATE TABLE event_log (
    id SERIAL PRIMARY KEY,
    event_type VARCHAR(50),
    event_data JSONB,
    source VARCHAR(50),
    severity VARCHAR(10) DEFAULT 'INFO',
    created_at TIMESTAMP DEFAULT NOW()
);

-- Indexes
CREATE INDEX idx_orders_user_id ON orders(user_id);
CREATE INDEX idx_orders_status ON orders(status);
CREATE INDEX idx_orders_created ON orders(created_at);
CREATE INDEX idx_order_items_order_id ON order_items(order_id);
CREATE INDEX idx_products_category ON products(category);
CREATE INDEX idx_sessions_user_id ON sessions(user_id);
CREATE INDEX idx_sessions_token ON sessions(token);
CREATE INDEX idx_sessions_active ON sessions(is_active) WHERE is_active = true;
CREATE INDEX idx_large_transactions_user ON large_transactions(user_id);
CREATE INDEX idx_large_transactions_status ON large_transactions(status);
CREATE INDEX idx_large_transactions_created ON large_transactions(created_at);
CREATE INDEX idx_event_log_type ON event_log(event_type);
CREATE INDEX idx_event_log_created ON event_log(created_at);

-- Grant permissions
GRANT ALL ON ALL TABLES IN SCHEMA public TO app_user;
GRANT ALL ON ALL SEQUENCES IN SCHEMA public TO app_user;
GRANT SELECT ON ALL TABLES IN SCHEMA public TO readonly;
GRANT ALL ON ALL TABLES IN SCHEMA public TO admin;
GRANT ALL ON ALL SEQUENCES IN SCHEMA public TO admin;
GRANT ALL ON large_transactions, event_log, orders, order_items TO batch;
GRANT USAGE ON ALL SEQUENCES IN SCHEMA public TO batch;

-- PL/pgSQL function that emits RAISE WARNING (simulates application warnings)
CREATE OR REPLACE FUNCTION check_order_integrity(p_order_id INTEGER)
RETURNS BOOLEAN AS $$
DECLARE
    v_amount DECIMAL;
    v_user_id INTEGER;
    v_status VARCHAR;
BEGIN
    SELECT amount, user_id, status INTO v_amount, v_user_id, v_status
    FROM orders WHERE id = p_order_id;

    IF NOT FOUND THEN
        RAISE WARNING 'Commande #% introuvable lors de la vérification d''intégrité', p_order_id;
        RETURN FALSE;
    END IF;

    IF v_amount > 1000 THEN
        RAISE WARNING 'Montant élevé détecté sur commande #%: % EUR — vérification manuelle requise', p_order_id, v_amount;
    END IF;

    IF v_status = 'pending' AND v_amount > 500 THEN
        RAISE NOTICE 'Commande #% en attente avec montant % EUR', p_order_id, v_amount;
    END IF;

    RETURN TRUE;
END;
$$ LANGUAGE plpgsql;

-- Table for autovacuum page reclaim testing (no index = faster vacuum, wide rows)
CREATE TABLE bloat_test (
    id SERIAL PRIMARY KEY,
    payload TEXT NOT NULL,
    created_at TIMESTAMP DEFAULT NOW()
);
-- Aggressive autovacuum settings so reclaim happens quickly
ALTER TABLE bloat_test SET (
    autovacuum_vacuum_threshold = 100,
    autovacuum_vacuum_scale_factor = 0.01
);

-- Table for lock contention tests (persistent, not dropped between runs)
CREATE TABLE lock_test (id INT PRIMARY KEY, value INT);
INSERT INTO lock_test SELECT g, g*10 FROM generate_series(1,10) g;
GRANT ALL ON lock_test TO app_user, batch;
GRANT ALL ON bloat_test TO batch;
GRANT USAGE ON SEQUENCE bloat_test_id_seq TO batch;

-- Insert initial users (will be referenced by webapp queries)
INSERT INTO users (username, email, profile_data) VALUES
    ('john_doe', 'john@example.com', 'Regular customer since 2020'),
    ('jane_smith', 'jane@example.com', 'Premium member'),
    ('bob_wilson', 'bob@example.com', 'Business account'),
    ('alice_jones', 'alice@example.com', 'VIP customer'),
    ('charlie_brown', 'charlie@example.com', 'New customer'),
    ('diana_prince', 'diana@example.com', 'Wholesale buyer'),
    ('edward_norton', 'edward@example.com', 'Regular customer'),
    ('fiona_apple', 'fiona@example.com', 'Premium member'),
    ('george_lucas', 'george@example.com', 'Business account'),
    ('helen_troy', 'helen@example.com', 'Regular customer');

-- Insert products
INSERT INTO products (name, description, price, stock, category) VALUES
    ('Widget A', 'Basic widget for everyday use', 19.99, 100, 'widgets'),
    ('Widget B', 'Advanced widget with extra features', 29.99, 50, 'widgets'),
    ('Widget Pro', 'Professional grade widget', 49.99, 25, 'widgets'),
    ('Gadget X', 'Entry-level gadget', 49.99, 75, 'gadgets'),
    ('Gadget Y', 'Mid-range gadget', 99.99, 25, 'gadgets'),
    ('Gadget Z', 'Premium gadget', 199.99, 10, 'gadgets'),
    ('Tool Basic', 'Essential tool', 14.99, 200, 'tools'),
    ('Tool Pro', 'Professional tool', 149.99, 30, 'tools'),
    ('Accessory Pack', 'Bundle of accessories', 24.99, 150, 'accessories'),
    ('Premium Bundle', 'Complete solution package', 299.99, 20, 'bundles');

-- =============================================================================
-- SETUP analytics DATABASE
-- =============================================================================
\connect analytics

-- Analytics tables
CREATE TABLE events (
    id SERIAL PRIMARY KEY,
    event_type VARCHAR(50) NOT NULL,
    user_id INTEGER,
    session_id VARCHAR(100),
    payload JSONB,
    created_at TIMESTAMP DEFAULT NOW()
);

CREATE TABLE metrics (
    id SERIAL PRIMARY KEY,
    metric_name VARCHAR(50) NOT NULL,
    metric_value DECIMAL(15,4),
    dimensions JSONB,
    recorded_at TIMESTAMP DEFAULT NOW()
);

CREATE TABLE reports (
    id SERIAL PRIMARY KEY,
    report_name VARCHAR(100) NOT NULL,
    report_type VARCHAR(50),
    parameters JSONB,
    generated_at TIMESTAMP DEFAULT NOW(),
    data JSONB
);

CREATE TABLE daily_aggregates (
    id SERIAL PRIMARY KEY,
    date DATE NOT NULL,
    metric_name VARCHAR(50) NOT NULL,
    value DECIMAL(15,4),
    count INTEGER,
    UNIQUE(date, metric_name)
);

-- Indexes
CREATE INDEX idx_events_type ON events(event_type);
CREATE INDEX idx_events_user ON events(user_id);
CREATE INDEX idx_events_created ON events(created_at);
CREATE INDEX idx_metrics_name ON metrics(metric_name);
CREATE INDEX idx_metrics_recorded ON metrics(recorded_at);
CREATE INDEX idx_daily_aggregates_date ON daily_aggregates(date);

-- Grant permissions
GRANT ALL ON ALL TABLES IN SCHEMA public TO analyst;
GRANT ALL ON ALL SEQUENCES IN SCHEMA public TO analyst;
GRANT SELECT ON ALL TABLES IN SCHEMA public TO readonly;
GRANT ALL ON ALL TABLES IN SCHEMA public TO admin;
GRANT ALL ON ALL SEQUENCES IN SCHEMA public TO admin;

-- Return to postgres database
\connect postgres

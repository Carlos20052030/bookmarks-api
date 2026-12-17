-- Remove cancel_at_period_end column from users table
ALTER TABLE users
    DROP COLUMN IF EXISTS cancel_at_period_end;
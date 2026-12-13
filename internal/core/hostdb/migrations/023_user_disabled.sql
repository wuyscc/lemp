-- A disabled panel user cannot log in, and its sessions and API tokens stop
-- working. The row stays so audit history and site ownership keep their user.
ALTER TABLE users ADD COLUMN disabled INTEGER NOT NULL DEFAULT 0;

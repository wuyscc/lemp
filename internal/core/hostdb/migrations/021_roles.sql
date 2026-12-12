-- Groundwork for several panel users. Every existing user stays an admin.
-- roles: admin (everything), operator (sites and their data, no server-wide
-- settings), viewer (read-only).
ALTER TABLE users ADD COLUMN role TEXT NOT NULL DEFAULT 'admin' CHECK (role IN ('admin', 'operator', 'viewer'));
-- The panel user that owns a site; NULL means no owner (admins only).
ALTER TABLE sites ADD COLUMN owner_id INTEGER REFERENCES users(id) ON DELETE SET NULL;

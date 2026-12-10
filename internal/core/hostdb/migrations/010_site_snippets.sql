-- Enabled nginx snippets of a site (internal/core/stack/nginx/snippets):
-- JSON [{"name": "gzip", "vars": {"level": "5"}}], vars fully resolved.
-- The vhost includes them, so a re-render keeps them.
ALTER TABLE sites ADD COLUMN snippets TEXT NOT NULL DEFAULT '[]';

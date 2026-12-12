-- Set when the certificate left out www.<domain> because it had no DNS record.
ALTER TABLE site_https_setup ADD COLUMN www_skipped INTEGER NOT NULL DEFAULT 0;

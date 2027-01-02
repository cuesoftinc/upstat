-- The latest TLS certificate expiry a probe reported, for the monitor page
-- and certificate-expiry warnings (issue #391, OBS-011). NULL for plain-HTTP
-- targets and until the first successful HTTPS check.
ALTER TABLE monitors ADD COLUMN last_cert_not_after timestamptz;

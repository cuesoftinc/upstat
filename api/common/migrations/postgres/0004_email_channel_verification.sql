-- Email alert targets are usable only after the user proves mailbox access.
ALTER TABLE channels
  ADD COLUMN email_verification_code_hash text NOT NULL DEFAULT '',
  ADD COLUMN email_verification_expires_at timestamptz,
  ADD COLUMN email_verification_attempts integer NOT NULL DEFAULT 0;

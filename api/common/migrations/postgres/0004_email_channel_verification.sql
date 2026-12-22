-- Email alert targets are usable only after the user proves mailbox access.
ALTER TABLE channels
  ADD COLUMN email_verification_code_hash text NOT NULL DEFAULT '',
  ADD COLUMN email_verification_expires_at timestamptz,
  ADD COLUMN email_verification_attempts integer NOT NULL DEFAULT 0;

-- Channels verified under the old Brevo-accepted flow never proved mailbox
-- ownership, so they must re-verify with a code before receiving alerts.
UPDATE channels SET health = 'unverified', verified_once = false, failure_note = ''
  WHERE kind = 'email' AND verified_once;

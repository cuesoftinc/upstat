-- Synthetic alerting (OBS-011/#388): consecutive failed runs move a check
-- to down at the threshold, and the next pass moves it back to up.
-- The CHECK constraints dropped below are the names Postgres auto-generated
-- for the inline checks in 0001_core.sql (<table>_<column>_check).
ALTER TABLE synthetics
  ADD COLUMN status text NOT NULL DEFAULT 'pending'
    CHECK (status IN ('pending', 'up', 'down')),
  ADD COLUMN consecutive_failures integer NOT NULL DEFAULT 0,
  ADD COLUMN last_transition_seq bigint NOT NULL DEFAULT 0;

CREATE TABLE synthetic_transitions (
  id                   uuid PRIMARY KEY,
  org_id               uuid NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
  check_id             uuid NOT NULL REFERENCES synthetics (id) ON DELETE CASCADE,
  seq                  bigint NOT NULL,
  from_status          text NOT NULL,
  to_status            text NOT NULL,
  cause                text NOT NULL DEFAULT '',
  consecutive_failures integer NOT NULL DEFAULT 0,
  at                   timestamptz NOT NULL,
  UNIQUE (check_id, seq)
);
ALTER TABLE synthetic_transitions ENABLE ROW LEVEL SECURITY;
ALTER TABLE synthetic_transitions FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant ON synthetic_transitions USING (
  current_setting('upstat.bypass', true) = 'on'
  OR org_id = nullif(current_setting('upstat.org_id', true), '')::uuid);

ALTER TABLE incidents DROP CONSTRAINT IF EXISTS incidents_source_check;
ALTER TABLE incidents ADD CONSTRAINT incidents_source_check
  CHECK (source IN ('monitor', 'manual', 'synthetic'));
ALTER TABLE incidents ADD COLUMN synthetic_check_id uuid REFERENCES synthetics (id) ON DELETE SET NULL;
CREATE UNIQUE INDEX incidents_open_synthetic ON incidents (synthetic_check_id)
  WHERE source = 'synthetic' AND status <> 'resolved';

ALTER TABLE rules DROP CONSTRAINT IF EXISTS rules_signal_check;
ALTER TABLE rules ADD CONSTRAINT rules_signal_check
  CHECK (signal IN ('uptime', 'metric', 'log', 'trace', 'slo_burn', 'synthetic'));

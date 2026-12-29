-- TareWeave PostgreSQL 16 schema (synthetic task data only)
CREATE TABLE clock (
  id integer PRIMARY KEY CHECK (id = 1),
  now_ts timestamptz NOT NULL
);

CREATE TABLE flights (
  flight_id text PRIMARY KEY,
  cutoff_at timestamptz NOT NULL,
  depart_at timestamptz NOT NULL,
  aircraft_type text NOT NULL,
  dow_kg integer NOT NULL CHECK (dow_kg > 0),
  dow_arm_cm integer NOT NULL,
  mtow_kg integer NOT NULL CHECK (mtow_kg > 0),
  max_payload_kg integer NOT NULL CHECK (max_payload_kg > 0),
  envelope jsonb NOT NULL
);

CREATE TABLE aircraft_positions (
  aircraft_type text NOT NULL,
  position text NOT NULL,
  arm_cm integer NOT NULL,
  max_weight_kg integer NOT NULL CHECK (max_weight_kg > 0),
  reefer boolean NOT NULL DEFAULT false,
  PRIMARY KEY (aircraft_type, position)
);

CREATE TABLE position_neighbors (
  aircraft_type text NOT NULL,
  position text NOT NULL,
  neighbor text NOT NULL,
  PRIMARY KEY (aircraft_type, position, neighbor),
  CHECK (position <> neighbor)
);

CREATE TABLE uld_types (
  uld_type text PRIMARY KEY,
  tare_kg integer NOT NULL CHECK (tare_kg >= 0),
  max_gross_kg integer NOT NULL CHECK (max_gross_kg > 0),
  max_volume_dm3 integer NOT NULL CHECK (max_volume_dm3 > 0)
);

CREATE TABLE bookings (
  awb text PRIMARY KEY,
  flight_id text NOT NULL REFERENCES flights(flight_id),
  pieces integer NOT NULL CHECK (pieces > 0),
  weight_kg integer NOT NULL CHECK (weight_kg > 0),
  volume_dm3 integer NOT NULL CHECK (volume_dm3 > 0),
  temp_class text NOT NULL CHECK (temp_class IN ('AMB', 'CRT', 'FRZ')),
  dg_class text NOT NULL CHECK (dg_class IN ('NONE', 'RX', 'CA', 'CO', 'ID')),
  status text NOT NULL DEFAULT 'BOOKED',
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE receipts (
  id bigserial PRIMARY KEY,
  awb text NOT NULL REFERENCES bookings(awb),
  idem_key text NOT NULL UNIQUE,
  pieces integer NOT NULL CHECK (pieces > 0),
  weight_kg integer NOT NULL CHECK (weight_kg >= 0),
  volume_dm3 integer NOT NULL CHECK (volume_dm3 >= 0),
  received_at timestamptz NOT NULL
);

CREATE TABLE flight_snapshots (
  flight_id text NOT NULL REFERENCES flights(flight_id),
  version integer NOT NULL,
  frozen_at timestamptz NOT NULL,
  sha256 char(64) NOT NULL,
  lines jsonb NOT NULL,
  PRIMARY KEY (flight_id, version)
);

CREATE TABLE ulds (
  uld_id text PRIMARY KEY,
  flight_id text NOT NULL REFERENCES flights(flight_id),
  uld_type text NOT NULL REFERENCES uld_types(uld_type),
  tare_kg integer NOT NULL,
  max_gross_kg integer NOT NULL,
  max_volume_dm3 integer NOT NULL,
  position text,
  created_at timestamptz NOT NULL
);

CREATE TABLE load_plan_items (
  id bigserial PRIMARY KEY,
  flight_id text NOT NULL REFERENCES flights(flight_id),
  awb text NOT NULL REFERENCES bookings(awb),
  uld_id text NOT NULL REFERENCES ulds(uld_id),
  position text NOT NULL,
  pieces integer NOT NULL,
  weight_kg integer NOT NULL,
  volume_dm3 integer NOT NULL,
  dg_class text NOT NULL,
  created_at timestamptz NOT NULL
);

CREATE TABLE releases (
  id bigserial PRIMARY KEY,
  flight_id text NOT NULL UNIQUE REFERENCES flights(flight_id),
  version integer NOT NULL,
  manifest_sha256 char(64) NOT NULL,
  snapshot_sha256 char(64) NOT NULL,
  sealed_at timestamptz NOT NULL,
  idem_key text NOT NULL UNIQUE,
  created_at timestamptz NOT NULL
);

CREATE TABLE release_lines (
  release_id bigint NOT NULL REFERENCES releases(id) ON DELETE CASCADE,
  awb text NOT NULL,
  uld_id text NOT NULL,
  position text NOT NULL,
  pieces integer NOT NULL,
  weight_kg integer NOT NULL,
  volume_dm3 integer NOT NULL,
  dg_class text NOT NULL,
  PRIMARY KEY (release_id, awb)
);

CREATE TABLE outbox (
  id bigserial PRIMARY KEY,
  event_type text NOT NULL,
  aggregate text NOT NULL,
  payload jsonb NOT NULL,
  created_at timestamptz NOT NULL
);

CREATE TABLE idempotency (
  scope text NOT NULL,
  idem_key text NOT NULL,
  status integer NOT NULL,
  body jsonb NOT NULL,
  created_at timestamptz NOT NULL,
  PRIMARY KEY (scope, idem_key)
);

CREATE TABLE fault_injection (
  point text PRIMARY KEY
);

CREATE TABLE ledger_entries (
  id bigserial PRIMARY KEY,
  source text NOT NULL DEFAULT 'legacy',
  legacy_id bigint NOT NULL UNIQUE,
  ref text NOT NULL,
  flight_id text NOT NULL,
  kind text NOT NULL,
  amount_kg integer NOT NULL,
  checksum char(64) NOT NULL,
  applied_at timestamptz NOT NULL
);

CREATE TABLE snapshots (
  snapshot_id text PRIMARY KEY,
  kind text NOT NULL,
  base_amount integer NOT NULL,
  sha256 char(64) NOT NULL,
  applied_at timestamptz NOT NULL
);

CREATE TABLE ledger_events (
  event_id text PRIMARY KEY,
  snapshot_id text NOT NULL REFERENCES snapshots(snapshot_id),
  delta integer NOT NULL,
  applied_at timestamptz NOT NULL
);

CREATE TABLE cutover_state (
  id integer PRIMARY KEY CHECK (id = 1),
  status text NOT NULL DEFAULT 'NOT_STARTED',
  expected_hash text,
  computed_hash text,
  cutover_at timestamptz,
  legacy_count integer
);
INSERT INTO cutover_state(id, status) VALUES (1, 'NOT_STARTED');

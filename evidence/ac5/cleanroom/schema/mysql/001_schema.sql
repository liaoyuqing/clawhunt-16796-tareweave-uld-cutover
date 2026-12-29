-- TareWeave legacy MySQL 8.0 schema (synthetic task data only)
CREATE TABLE legacy_flights (
  flight_id varchar(32) PRIMARY KEY,
  cutoff_at datetime NOT NULL,
  depart_at datetime NOT NULL
);

CREATE TABLE legacy_bookings (
  awb varchar(32) PRIMARY KEY,
  flight_id varchar(32) NOT NULL,
  pieces int NOT NULL,
  weight_kg int NOT NULL,
  volume_dm3 int NOT NULL,
  temp_class varchar(8) NOT NULL,
  dg_class varchar(8) NOT NULL,
  cutoff_at datetime NOT NULL,
  received_pieces int NOT NULL DEFAULT 0
);

CREATE TABLE legacy_ledger (
  id bigint PRIMARY KEY,
  ref varchar(32) NOT NULL,
  flight_id varchar(32) NOT NULL,
  kind varchar(32) NOT NULL,
  amount_kg int NOT NULL,
  checksum char(64) NOT NULL
);

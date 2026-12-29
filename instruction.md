# TareWeave — air-belly ULD load planning and cutover migration

## Mission

An air cargo terminal in a fictional country runs an in-house legacy station on Ruby 3.2 / Rails 7.1 and MySQL 8.0. The legacy service (`legacy`, port 8000) is still online for read-only reference, but its behaviour is known to be wrong in several places: it accepts receipts exactly at the cutoff instant, has no idempotency and no over-receipt guard, computes centre of gravity with binary floats and treats the envelope as an open interval.

Known defects of the legacy service are *not* the specification. Your job is a behavioural migration: implement three new Go 1.23 services in `environment/app/src` that run against the provided PostgreSQL 16 database, meet the contract below exactly, and are safe to run concurrently.

The legacy MySQL database is the source for the final cutover. Your `bridged` service imports its ledger, replays event snapshots idempotently, reconciles the two stores and performs a hash-gated cutover. It also answers legacy-id lookups after import.

## Repository layout

```
instruction.md                  this contract
environment/
  docker-compose.yaml           Postgres 16, MySQL 8.0, legacy Rails, Go app, grader
  app.Dockerfile                the image built from environment/app
  app/src/                      Go module `tareweave` — YOUR WORK GOES HERE
    cmd/acceptd, cmd/plannerd, cmd/bridged   starter mains (healthz + 501)
    internal/api/*.go                        starter handlers
  app/bin/services.sh           start/stop/restart/status/rebuild the three processes
  app/bin/db_reset.sh           reload Postgres schema + seed from /pg-init
  pg/init/                      schema and locked seed (do NOT edit)
  fixtures/                     locked seed manifest, isolation matrix, legacy ledger
  mysql-init/, legacy/          legacy MySQL schema, seed and Rails service
solution/                       reference patch and reference source
tests/                          black-box grader (do NOT edit)
checks/, tools/, plan/          acceptance gates and evidence build-out
```

The module uses only the vendored dependencies already present (`pgx/v5` stdlib, `go-sql-driver/mysql`). `go build -mod=vendor` works offline. Only files under `environment/app/src` are yours to change; the grader, the schema, the seed fixtures and the legacy service are fixed.

## Running the environment

```
docker compose -f environment/docker-compose.yaml build app legacy grader
docker compose -f environment/docker-compose.yaml up -d --wait app legacy
docker compose -f environment/docker-compose.yaml ps
docker compose -f environment/docker-compose.yaml exec app bash /app/bin/services.sh status
docker compose -f environment/docker-compose.yaml exec app bash /app/bin/db_reset.sh
docker compose -f environment/docker-compose.yaml run --rm --no-deps grader python3 /tests/probe_once.py
```

The `app` container sleeps after starting the three processes. After changing source, run `docker compose exec app bash /app/bin/services.sh rebuild` (it rebuilds the three binaries in `/app/src` and restarts them). The container user is non-root (uid 10001). The internal Docker network has no outbound access. Endpoints in the compose file are `acceptd` on 8081, `plannerd` on 8082, `bridged` on 8083, `legacy` on 8000; inside the containers they are reached by service name (`app`, `legacy`, `postgres`, `mysql`). The database credentials are the fixed synthetic ones in `docker-compose.yaml`.

Schema, tables and views are fixed. Read `environment/pg/init/001_schema.sql` before implementing. Useful facts: `clock` has one row and is the *only* source of `now`; ids are bigserial; `releases.flight_id` is UNIQUE; `receipts.idem_key` is UNIQUE; `idempotency(scope, idem_key)` stores the HTTP status and JSON body for replays; `fault_injection(point)` holds active fault points; `cutover_state(id=1)` starts at `NOT_STARTED`.

## Error contract

All errors use one envelope, including 400/404/409/422/500:

```json
{"error": {"code": "SOME_CODE", "message": "human readable", "details": {}}}
```

`details` is optional. A malformed JSON body, an empty body or trailing JSON is `400 BAD_BODY`. Missing or empty `Idempotency-Key` on receipt/release is `400 IDEMPOTENCY_KEY_REQUIRED` (keys longer than 128 chars: `400 IDEMPOTENCY_KEY_INVALID`). Timestamps in responses use UTC RFC 3339 with a literal `Z` and second precision, e.g. `2026-03-01T09:00:00Z`.

## `acceptd` — port 8081 (bookings, receipts, freeze)

### `PUT /admin/clock`
Request `{"now": "<RFC3339>"}`. Sets the single clock row and returns `200 {"now": "<UTC>"}`. Operations below read this clock rather than the host clock. Invalid input: `400 BAD_CLOCK`.

### `POST /bookings`
Request: `awb` (1–32 chars after trimming), `flight_id`, `pieces` (>0), `weight_kg` (>0), `volume_dm3` (>0), `temp_class` one of `AMB|CRT|FRZ`, `dg_class` one of `NONE|RX|CA|CO|ID`. Returns `201` with the stored booking, status `BOOKED`, and zeroed received totals. `422 VALIDATION` for bad fields, `404 FLIGHT_NOT_FOUND` for an unknown flight, `409 AWB_EXISTS` for a duplicate AWB. `created_at` is the clock value.

### `GET /bookings/{awb}`
`200` with `awb, flight_id, pieces, weight_kg, volume_dm3, temp_class, dg_class, status, received_pieces, received_weight_kg, received_volume_dm3`; received totals are live sums over receipts. `404 BOOKING_NOT_FOUND` if absent.

### `POST /receipts`
Header `Idempotency-Key` is required. Request: `awb`, `pieces` (>0), `weight_kg` (>=0), `volume_dm3` (>=0). Behaviour in a single transaction:

1. If `(scope='receipt', Idempotency-Key)` already has a stored response, return that exact status and body again without any other side effect (even if the flight is now frozen or the clock has moved).
2. Validate the body (`422 VALIDATION`), lock the booking (`404 BOOKING_NOT_FOUND`).
3. If the flight already has a snapshot, reject `409 FLIGHT_FROZEN`. Receipts created before freezing remain readable but the snapshot never changes afterwards.
4. If the clock is at or after `flights.cutoff_at`, reject `409 CUTOFF_CLOSED`. Equality is closed: `now >= cutoff` is rejected.
5. Sum current receipt pieces/weight/volume for the AWB. If any of pieces, weight or volume would exceed the booked amount, reject `422 OVER_RECEIPT`. Partial receipts are allowed and accumulate.
6. Insert the receipt with `received_at` = clock. Set booking status to `RECEIVED` only when received pieces, weight and volume all equal the booked values; otherwise `PARTIAL`.
7. Store the response `201` under `(scope='receipt', key)` and commit.

`201` body: `receipt_id, awb, pieces, weight_kg, volume_dm3, received_pieces, received_weight_kg, received_volume_dm3, status, received_at` (cumulative totals after this receipt).

### `POST /flights/{flight_id}/freeze`
Locks the flight. `404 FLIGHT_NOT_FOUND`; if a snapshot exists already `409 ALREADY_FROZEN`. Otherwise build one line per AWB of this flight that has received pieces > 0 (bookings with no receipts are excluded), using the *received* sums, ordered by AWB. The snapshot document is the UTF-8 JSON with this exact field order and no whitespace:

```json
{"flight_id":"...","lines":[{"awb":"...","pieces":0,"weight_kg":0,"volume_dm3":0}]}
```

`sha256` is the lowercase hex SHA-256 of those exact bytes (Go `json.Marshal` of the struct produces it; the field order shown is the struct order). Store `flight_snapshots(flight_id, version=1, frozen_at=clock, sha256, lines)`; mark bookings of the flight that have receipts as `FROZEN`. Commit and return `201 {flight_id, version, frozen_at, sha256, lines}`. A second freeze is always `409 ALREADY_FROZEN`, never a new version.

### `GET /flights/{flight_id}/snapshot`
`200 {flight_id, version, frozen_at, sha256, lines}` (lines AWB order) or `404 NOT_FROZEN`.

## `plannerd` — port 8082 (ULD, load plan, CG, seal, fault)

### `POST /ulds`
Request `{uld_id, flight_id, uld_type}`. Copies tare, max gross weight and max volume from `uld_types` into the `ulds` row; `position` starts NULL, `created_at` = clock. `201` body includes `uld_id, flight_id, uld_type, tare_kg, max_gross_kg, max_volume_dm3, position`. Errors: `422 VALIDATION` (empty id), `422 UNKNOWN_ULD_TYPE`, `404 FLIGHT_NOT_FOUND`, `409 ULD_EXISTS`.

### `POST /load-plan/items`
Request `{awb, uld_id, position}`. Assigns the whole frozen AWB to one ULD at a position. The item's pieces, weight and volume are copied from the frozen snapshot line (not from the live booking table). Checks, all inside one transaction with the flight locked:

| Situation | Status and code |
| --- | --- |
| empty field | `422 VALIDATION` |
| unknown ULD | `404 ULD_NOT_FOUND` |
| flight already sealed | `409 RELEASE_SEALED` |
| flight not frozen | `409 NOT_FROZEN` |
| AWB not in the snapshot (no receipt, other flight, unknown) | `422 AWB_NOT_IN_SNAPSHOT` |
| AWB already on the plan | `409 ALREADY_ASSIGNED` |
| position not configured for the aircraft type | `422 UNKNOWN_POSITION` |
| CRT or FRZ cargo at a non-reefer position | `422 TEMP_INCOMPATIBLE` |
| ULD already bound to a different position | `409 ULD_POSITION_CONFLICT` |
| another ULD already holds the position | `409 POSITION_OCCUPIED` |
| DG class conflicts with an item in the same ULD or at an adjacent position | `422 DG_ISOLATION` |
| tare + existing items + new item weight > ULD max gross | `422 ULD_OVERWEIGHT` |
| existing volume + new item volume > ULD max volume | `422 ULD_OVER_VOLUME` |
| tare + existing items + new item weight > position max weight | `422 POSITION_OVERWEIGHT` |
| DOW + payload after placement > aircraft MTOW | `422 MTOW_EXCEEDED` |
| payload after placement > aircraft max payload | `422 PAYLOAD_EXCEEDED` |

DG compatibility is symmetric and comes from the seeded isolation matrix: `NONE` conflicts with nothing; `RX` conflicts with `RX, CA, CO, ID`; `CA` and `CO` each conflict with `RX, CA, CO`; `ID` conflicts with `RX, ID`. A conflict is either inside the same ULD or between the requested position and any position listed as its neighbour for that aircraft type (the table is symmetric and stored per aircraft). Only placed ULDs count for neighbours. On success bind the ULD position when it was NULL and return `201` with `awb, uld_id, position, pieces, weight_kg, volume_dm3, dg_class, temp_class` (and an integer `id` is fine). Item payloads and weights are the snapshot line's values; `dg_class` comes from the booking.

The payload used for MTOW/max-payload at placement time is the sum over *placed* ULDs (position not NULL) of `tare_kg + sum(item weights in that ULD)`, plus the new item's weight. Items on unplaced ULDs cannot exist because assigning an item binds a position.

### `GET /flights/{flight_id}/plan`
`200 {flight_id, items: [...], report: {...}}`; items ordered by AWB then ULD id. `409 NOT_FROZEN` when there is no snapshot; `404 FLIGHT_NOT_FOUND` for an unknown flight.

### `POST /flights/{flight_id}/validate`
Computes the report below. If valid: `200` with the report. If invalid: `422` with the report as the top-level JSON body (it is *not* the error envelope). `409 NOT_FROZEN` without a snapshot.

The report is:

```json
{"ok": true, "errors": [], "flight_id": "TW101", "snapshot_sha256": "...", "total_weight_kg": 0, "payload_kg": 0, "moment_kg_cm": 0, "cg_centi_cm": 0, "lo_centi_cm": 0, "hi_centi_cm": 0, "ulds": [{"uld_id": "...", "uld_type": "AKE", "position": "P1", "tare_kg": 60, "items_weight_kg": 0, "gross_kg": 60, "volume_dm3": 0, "awb_count": 0}]}
```

`errors` is a sorted list of distinct codes, `ok` is true iff it is empty. Every failure below contributes its code:

- `PIECE_CONSERVATION`: a snapshot AWB has no plan item, or the summed item pieces/weight/volume differ from the snapshot line.
- `DUPLICATE_ASSIGNMENT`: a snapshot AWB appears in more than one plan item.
- `UNKNOWN_AWB`: a plan item's AWB is not in the snapshot.
- `UNKNOWN_ULD`: a plan item points at a ULD that does not exist on this flight.
- `MISSING_POSITION`: an item's ULD has no position, or its stored position is empty.
- `UNKNOWN_POSITION`: a placed ULD's position is not configured for the aircraft type.
- `ULD_OVERWEIGHT`, `ULD_OVER_VOLUME`, `POSITION_OVERWEIGHT`, `TEMP_INCOMPATIBLE`, `POSITION_CONFLICT` (two ULDs on one position), `DG_ISOLATION` (same ULD or adjacent positions), `MTOW_EXCEEDED`, `PAYLOAD_EXCEEDED`, `CG_OUT_OF_ENVELOPE` — each re-checked from stored rows, not only at assignment time.
- `ulds` lists all ULDs of the flight ordered by id, including unplaced ones (gross = tare for those), and gross includes tare.

### Centre of gravity and envelope

Everything is integer arithmetic, in kg, cm and cm×100 (centi-cm). For all **placed** ULDs:

```
payload_kg     = sum over placed ULDs of gross_kg = tare_kg + sum(item weights)
moment_kg_cm   = dow_kg * dow_arm_cm  +  sum over placed ULDs of gross_kg * position_arm_cm
total_weight_kg = dow_kg + payload_kg
```

`total_weight_kg` must be <= `mtow_kg` and `payload_kg` must be <= `max_payload_kg`. The envelope is the ordered list of `{weight_kg, lo_cm, hi_cm}` knots stored in `flights.envelope`. Sort knots by weight. For a total weight at or below the lowest knot use the lowest knot's bounds; at or above the highest knot use the highest knot's bounds. Between adjacent knots `a` and `b` (weights differ), with `t = total_weight_kg - a.weight_kg` and `dw = b.weight_kg - a.weight_kg`:

```
lo_centi_cm = a.lo_cm*100 + floor_div((b.lo_cm - a.lo_cm)*100*t, dw)
hi_centi_cm = a.hi_cm*100 + floor_div((b.hi_cm - a.hi_cm)*100*t, dw)
```

where `floor_div` rounds toward negative infinity (Go integer division truncates toward zero; convert negatives correctly). Bounds are inclusive: the plan is inside the envelope iff `lo_centi_cm * total_weight_kg <= moment_kg_cm * 100 <= hi_centi_cm * total_weight_kg`. `cg_centi_cm = floor_div(moment_kg_cm * 100, total_weight_kg)` (0 for a zero total). Report `lo_centi_cm` and `hi_centi_cm` at the computed weight. The frozen snapshot's `sha256` is reported as `snapshot_sha256`.

### `POST /flights/{flight_id}/release`
Header `Idempotency-Key` required. In one transaction, with the flight locked:

1. Unknown flight: `404 FLIGHT_NOT_FOUND`.
2. Replay lookup on `(scope='release', key)`: if present, return the stored status and body exactly, even after sealing and after a restart.
3. If a release row for the flight exists: `409 ALREADY_SEALED`.
4. Recompute the plan report. No snapshot: `409 NOT_FROZEN`. Invalid plan: `422 PLAN_INVALID` with details containing `errors` and `report`; nothing is written.
5. `sealed_at` = current clock (UTC, second precision), `version` = 1. Release lines are the plan items ordered by AWB: `{awb, uld_id, position, pieces, weight_kg, volume_dm3, dg_class}`. The manifest document is the compact JSON with exactly this field order:

```json
{"flight_id":"...","version":1,"snapshot_sha256":"...","sealed_at":"...","lines":[{"awb":"...","uld_id":"...","position":"...","pieces":0,"weight_kg":0,"volume_dm3":0,"dg_class":"NONE"}]}
```

`manifest_sha256` is the lowercase hex SHA-256 of those exact bytes. Insert the `releases` row, all `release_lines`, and one `outbox` row (`event_type='ReleaseSealed'`, `aggregate=flight_id`, `payload` = the manifest JSON, `created_at` = clock). Store the `200` response under `(scope='release', key)` and commit.

Fault injection: if `fault_injection` contains `after_release_insert` (after the releases insert), `after_release_lines` (after all lines) or `after_outbox_insert` (after the outbox insert), respond `500 FAULT_INJECTED` and roll back the whole transaction — no release, no lines, no outbox, no idempotency record. Retrying the same key after the fault is cleared must succeed with a fresh `200`.

Two concurrent releases with different keys for one flight must yield exactly one `200` and one `409 ALREADY_SEALED`, one release row and one outbox row. Serialise per flight (row lock or advisory lock).

`200` body: `{flight_id, version, manifest_sha256, snapshot_sha256, sealed_at, lines, integrity_ok}` with `integrity_ok: true`.

### `GET /flights/{flight_id}/release`
`200` with the same fields as the release body; `integrity_ok` is recomputed by rebuilding the manifest document from the stored row and lines and comparing its SHA-256 with `manifest_sha256`. Lines are ordered by AWB. `404 NO_RELEASE` if not sealed. The response is byte-for-byte stable across restarts and clock changes; `sealed_at` never follows the clock after sealing.

### `PUT /admin/fault`
Request `{"point": "after_release_insert"}` adds a fault point; `{"point": ""}` clears all. `200 {"faults": ["..."]}` sorted. Unknown points are stored but have no effect.

## `bridged` — port 8083 (legacy ledger import, replay, cutover)

The legacy ledger is the MySQL table `legacy_ledger(id, ref, flight_id, kind, amount_kg, checksum)`. Rows are ordered by id. Two fixture formats are fixed:

- per-row checksum: `sha256("<id>|<ref>|<flight_id>|<kind>|<amount_kg>")` (UTF-8, lowercase hex);
- ledger hash: `sha256` of the concatenation of `"<id>|<ref>|<flight_id>|<kind>|<amount_kg>|<checksum>\n"` for every row ordered by id.

### `POST /sync`
Read all legacy rows. If any row's checksum does not match its content, return `409 LEGACY_CHECKSUM_MISMATCH` and import nothing. If `cutover_state.status` is `COMPLETE`, return `409 CUTOVER_COMPLETE`. Otherwise, in a transaction, insert each row into `ledger_entries(source='legacy', legacy_id, ref, flight_id, kind, amount_kg, checksum, applied_at=clock)` with `ON CONFLICT (legacy_id) DO NOTHING`; count rows actually inserted as `imported`, conflicts as `skipped`. `applied_at` of existing rows is not changed. Return `200 {scanned, imported, skipped, legacy_count, pg_count, legacy_hash}` where `scanned` and `legacy_count` equal the number of legacy rows, and `pg_count` is the total number of `ledger_entries` rows after the sync.

### `POST /replay`
Request `{snapshot_id, kind, base_amount, events: [{event_id, delta}]}`. Validate non-empty `snapshot_id` and `kind`, non-empty `event_id`s and reject an event id repeated within the request with `422 DUPLICATE_EVENT_IN_REQUEST`. `snapshot_id` is an idempotency boundary: the snapshot digest is `sha256` of the compact JSON `{"snapshot_id":"...","kind":"...","base_amount":0}` (that field order). If the snapshot row already exists with a different digest, return `409 SNAPSHOT_CONFLICT`; if it matches, use its stored base amount. If it does not exist, insert it. For each event: if the event id already exists with the same snapshot and delta, count `skipped`; if it exists with a different snapshot or delta, return `409 EVENT_CONFLICT`; otherwise insert it and count `applied`. Commit and return `200 {snapshot_id, applied, skipped, total_events, balance}` where `total_events` is the number of stored events for the snapshot and `balance` is the snapshot's original base amount plus the sum of stored deltas. A replay of the same request therefore applies nothing, keeps the balance, and reports all events skipped.

### `GET /replay/{snapshot_id}`
`200 {snapshot_id, applied, skipped, total_events, balance}`; `404 SNAPSHOT_NOT_FOUND` if absent. `balance` and `total_events` come from stored rows.

### `POST /reconcile`
Compare every MySQL row with PostgreSQL `ledger_entries` by `legacy_id`. Return `200 {balanced, differences, legacy_total, pg_total, missing, checksum_mismatch, extra}`: `missing` lists legacy ids not imported; `checksum_mismatch` lists ids whose stored PG checksum differs or whose MySQL row checksum is invalid; `extra` lists PG ids with no legacy row. All id lists are sorted. `differences` is the total count of those ids and `balanced` is true iff it is zero. `legacy_total` is the number of MySQL rows and `pg_total` the number of PG ledger rows. Reconciliation does not import or modify anything.

### `POST /cutover`
Request `{"expected_hash": "..."}`; empty is `422 VALIDATION`. Re-read the legacy rows and verify every per-row checksum (`409 LEGACY_CHECKSUM_MISMATCH`). Compute the ledger hash; if it differs from `expected_hash`, return `409 HASH_MISMATCH` and leave the state unchanged. In a transaction with `cutover_state` locked: if the status is already `COMPLETE`, return `409 ALREADY_CUTOVER`. Every legacy row must already be imported in `ledger_entries` with the same checksum; a missing row is `409 SYNC_INCOMPLETE`, a checksum difference is `409 RECONCILE_MISMATCH`. Then set `status='COMPLETE'`, `expected_hash`, `computed_hash`, `cutover_at=clock`, `legacy_count=<number of legacy rows>` and return `200 {status:'COMPLETE', expected_hash, computed_hash, cutover_at, legacy_count}`.

### `GET /cutover`
`200 {status, expected_hash, computed_hash, cutover_at, legacy_count}`; fields not yet set are JSON `null`.

### `GET /legacy/{id}`
Parse an integer id (`400 BAD_ID` otherwise). Look up `ledger_entries` by `legacy_id` and return `200 {pg_id, legacy_id, source, ref, flight_id, kind, amount_kg, checksum, applied_at, cutover_complete, cutover_at}`; `404 NOT_FOUND` if the row has not been imported. `cutover_complete` is true iff the cutover state is `COMPLETE`.

## How it is graded

The grader is a black-box Python program in the `grader` container. It talks to the three services over HTTP and reads PostgreSQL and MySQL directly, recomputing everything it checks. It creates its own flights, aircraft types, positions, neighbours and envelopes at run time (including values that do not appear in the seed), so hard-coding seed identifiers, answers or hashes will fail. Groups cover: cutoff equality; partial receipts and frozen snapshots; piece conservation and duplicate assignment; tare/volume/position limits; positions and DG isolation; integer moments and envelope interpolation; MTOW and max payload; concurrent/idempotent release; the three fault points; legacy sync/replay/reconciliation; hash-gated cutover and legacy back references; and immutability of releases after a process restart and a clock change. The reference solution passes all groups; the untouched starter fails all of them.

Remote access to external networks is unavailable and not needed. Do not modify or regenerate the fixtures, schema, seed, grader, solution directory, checks or plan. Leave the legacy Rails service as it is; it is intentionally defective and is only the system of record for the ledger cutover.

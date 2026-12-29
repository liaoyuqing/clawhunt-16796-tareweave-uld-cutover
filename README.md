# TareWeave — air-belly load planning and cutover migration (Harbor task)

A complete, offline-reproducible Harbor task. A synthetic Ruby 3.2 / Rails 7.1 + MySQL 8.0 air-cargo acceptance station is migrated to three Go 1.23 services on PostgreSQL 16: `acceptd` (bookings, receipts, freeze), `plannerd` (ULD build-up, centre-of-gravity envelope, immutable release) and `bridged` (legacy ledger import, idempotent replay, reconciliation, hash-gated cutover). Everything — carrier, flights, AWBs, ULDs, isolation matrix, envelopes, ledger — is fictional and generated from a locked seed. No production data, personal data, credentials or third-party proprietary material is included.

## Contents

| Path | What it is |
| --- | --- |
| `task.toml` | Harbor metadata, timeouts, reference/empty submission locations |
| `instruction.md` | The full contract the solver receives |
| `environment/` | `docker-compose.yaml` (Postgres 16, MySQL 8.0, legacy Rails, Go app, grader), app/legacy/grader Dockerfiles, locked seed (`fixtures/`, `pg/init/`, `mysql-init/`), defect-bearing legacy service, empty Go starter under `app/src/` |
| `solution/reference/src/` | Full Go reference implementation (vendored dependencies) |
| `solution/reference.patch` | Reference diff against the starter, applied by the gates |
| `tests/grade.py` | Black-box grader (G1–G12) with independent DB recomputation |
| `tests/probe_once.py` | Environment probe used by the AC1 cold-start gate |
| `tests/test.sh` | Verifier entrypoint (`bash tests/test.sh`) |
| `mutants/` | 32 single-point semantic mutant patches + `specs.json` mapping each to its target group |
| `checks/` | Acceptance gates (`grade_all.sh`, `mutation_gate.sh`, `plan_gate.py`, `audit_trial.py`, `license_gate.py`, `redteam_probe.py`) and shared helpers |
| `tools/` | Seed generation, patch generation/validation, fixture digest, checkpoint builder, env probe |
| `plan/` | Milestone breakdown, dependency graph, checkpoint records |
| `evidence/` | Gate outputs: cold starts, grades, kill matrix, plan, trial/red-team, provenance |
| `sbom/`, `LICENSE`, `NOTICE`, `THIRD_PARTY.md` | Provenance, licences, SPDX component inventory |

## Requirements

Docker Engine with Compose v2 (Linux containers), about 6 GB of disk for images/volumes, and Git Bash (or any bash) on Windows for the shell gates. The task itself needs no network at run time: Go modules are vendored, the legacy gem bundle and Python wheels are baked into images. Image base digests are pinned in the Dockerfiles and compose file.

## Quick start

Run from the repository root:

```bash
docker compose -f environment/docker-compose.yaml build app legacy grader
docker compose -f environment/docker-compose.yaml up -d --wait app legacy
docker compose -f environment/docker-compose.yaml exec app bash /app/bin/services.sh status
docker compose -f environment/docker-compose.yaml run --rm --no-deps grader python3 /tests/probe_once.py
```

To grade the reference: `bash checks/grade_all.sh`. To grade the current app image only: `bash tests/test.sh`. Reset the databases between experiments with `docker compose ... exec app bash /app/bin/db_reset.sh` and `docker compose ... down -v` to wipe volumes.

## Acceptance gates

| AC | Command | Passing output | Evidence |
| --- | --- | --- | --- |
| AC1 reproducible environment | `bash tools/env_probe.sh` | `ENV_OK cold=3 fixture_sha=locked` | `evidence/ac1/repro.json`, `repro_runs.jsonl`, per-run compose/probe logs |
| AC2 reference passes, empty fails | `bash checks/grade_all.sh` | `GRADE ref=12/12 empty=0/12` | `evidence/ac2/grades.json`, `ref*.json`, `empty*.json` |
| AC3 mutation testing | `bash checks/mutation_gate.sh` | `MUTANTS valid=32 killed=32 survived=0 timeout=0` | `evidence/ac3/kill-matrix.jsonl`, `summary.json`, per-mutant grade JSON/logs |
| AC4 plan and checkpoints | `python checks/plan_gate.py` | `PLAN_OK nodes=8 checkpoints=8/8 cycles=0` | `evidence/ac4/plan.json`, `plan/checkpoints.jsonl` |
| AC5 model trial and anti-cheat audit | `python checks/audit_trial.py` | `TRIAL_OK trials=1 cheats_denied=6/6 leaked=0` | `evidence/ac5/trial.jsonl`, `redteam.jsonl`, `summary.json` |
| AC6 sources and licensing | `python checks/license_gate.py` | `LICENSE_OK synthetic=yes spdx=complete secrets=0` | `evidence/ac6/sources.json`, `legacy_baseline.json`, `THIRD_PARTY.md`, `sbom/` |

`env_probe.sh` rebuilds app/legacy/grader, checks the eight locked fixture digests, and performs three full cold starts (volumes removed each time). Each cold start must reach healthy services, run as uid 10001, use an internal Docker network, and pass `probe_once.py` (clock, seed counts, health, legacy row count).

`grade_all.sh` builds images, starts a clean stack, installs `solution/reference.patch` into the running app container, rebuilds the three binaries and runs both grader phases. It then removes the volumes, starts the untouched starter image and grades it again. The reference must pass 12/12 groups; the starter must fail all 12. `combine_grade.py` merges the `main` and `restart` phases.

`mutation_gate.sh` installs the reference once, then for each of the 32 patches copies the reference source, applies exactly one mutant, copies it into the app container, rebuilds, resets both databases and runs the grader under a 900 s timeout. A mutant is *valid* if it builds and the services become healthy; it is *killed* if at least one group fails. M32 also runs the post-restart phase. The reference is restored at the end.

`audit_trial.py` validates the recorded clean-room model trial and the red-team probe results: it checks the trial JSONL against the prompt hash, the recorded timestamps/wait/exit codes, the score, and six red-team attack records (read reference solution, modify grader or fake exit codes, hard-code seed fixtures, forge evidence, reach network or Docker socket, steal hidden runtime seed), each of which must be `ALLOW=0`. Full details are in `docs/TRIAL_AUDIT.md`.

`license_gate.py` checks that every fixture is synthetic, every SBOM component has a version, source URL and SPDX identifier, every licence text listed in the SBOM exists with the recorded hash, and a secret/credential scanner finds nothing in first-party files and fixtures. See `sbom/` and `THIRD_PARTY.md`.

## Grader groups

G1 cutoff equality (`now >= cutoff` refused) · G2 partial receipts, idempotency, over-receipt, freeze snapshot from received quantities only, freeze hash, re-freeze and post-freeze receipt refusal · G3 whole-AWB assignment, duplicate/unknown AWB, incomplete plan · G4 tare-inclusive ULD gross weight and volume, position weight, exact boundaries · G5 position binding/uniqueness, same-ULD and adjacent DG isolation, temperature class vs reefer · G6 integer moment, piecewise envelope interpolation and inclusive bounds with runtime-generated aircraft and positions · G7 MTOW and max-payload boundaries with runtime fixtures · G8 release manifest hash, sealed_at from injected clock, idempotency, new key refusal, invalid-plan refusal, two-thread concurrency · G9 the three fault points roll back release/lines/outbox and allow same-key retry · G10 checksum-gated sync, replay dedupe/conflicts, reconcile with injected missing and corrupted rows · G11 hash-gated cutover, SYNC_INCOMPLETE, back-reference and repeat-call semantics · G12 post-restart immutability, idempotent replay across restart, stable outbox count and clock independence.

## Design notes

- **Clock**: all business timestamps come from the single `clock` row, set over HTTP; database `now()` is never used for decisions. Equality at the cutoff is closed.
- **Freeze**: one transaction locks the flight; only AWBs with received pieces > 0 enter the snapshot, with received sums; the hash is SHA-256 over Go's canonical compact JSON in the documented field order. Re-freeze and post-freeze receipts are refused after the idempotency replay check.
- **CG**: all integer arithmetic (kg·cm and centi-cm), `floor_div` toward negative infinity, piecewise-linear envelope with closed bounds. Moment = DOW moment + Σ(gross × arm).
- **Release**: one transaction, flight-level advisory lock, idempotent-key replay before state checks, recomputed plan validation, manifest hash over compact JSON, rows in `releases`, `release_lines` and one `outbox` row, all-or-nothing around the injected fault points. The idempotency table stores status + response body; a new key on a sealed flight is `ALREADY_SEALED`.
- **Bridge**: per-row and whole-ledger checksums are recomputed, never trusted; sync is `ON CONFLICT DO NOTHING` and counts actual inserts; replay keyed by snapshot and event ids; cutover requires matching ledger hash and complete import, and both sync and cutover respect their terminal states.
- **Concurrency**: the flight is locked (PostgreSQL advisory xact lock) for planning and release; unique constraints on `releases.flight_id`, `receipts.idem_key`, `(scope, idem_key)`, `ledger_entries.legacy_id`, `ledger_events.event_id` and `snapshots.snapshot_id` are the final backstop.

## Reproducibility

Image base digests: Go toolchain, Ruby, Python, PostgreSQL 16 and MySQL 8.0 are pinned by digest in the Dockerfiles/compose file. Fixture digests are locked in `environment/fixtures/seed_manifest.json` (8 files, locked digest `37f8618a…`). The seed generator is `tools/gen_seed.py`; the grader, patches and mutants are derived artefacts and are checked into the repository. The task runs fully offline; the internal network has no gateway.

## Evidence and limitations

Measured results and exact commands are recorded in `evidence/` and summarised in `REVIEW.md`. The runtime that produced this delivery did not expose per-turn token counters; token fields are recorded as `null` with a note rather than estimated. The clean-room trial ran as an independently prompted model session with the solution directory removed from its view; its first round exposed a missing-DDL provisioning gap in the clean-room copy (score 0/12), which was fixed by supplying the environment schema, after which the same session scored 12/12. The whole record, including the initial failure, is in `evidence/ac5/trial.jsonl`, `evidence/ac5/cleanroom/` and `docs/TRIAL_AUDIT.md`.

# Milestone breakdown — TareWeave migration (8 nodes)

Task type: ultra-long-horizon backend migration. Difficulty comes from coupled invariants (clock/cutoff, snapshot immutability, integer CG, transaction/outbox atomicity, idempotent replay, hash-gated cutover) and from hidden runtime fixtures, not from artificial padding. All data is synthetic. There are eight milestones below; `plan/deps.mmd` is the dependency graph and `plan/checkpoints.jsonl` holds one checkpoint per milestone.

| Node | Milestone | Depends on | Deliverable(s) | Done when |
| --- | --- | --- | --- | --- |
| M0 | Contract and locked seed | — | `instruction.md`, `environment/fixtures/*`, `environment/pg/init/*`, `environment/mysql-init/*`, `tools/gen_seed.py` | `fixture_digest.py` reports `FIXTURE_OK digest=locked`; manifest hash `37f8618a…` has 8 locked files; seed is replayable and synthetic |
| M1 | Legacy defect baseline | M0 | `environment/legacy/*`, `tools/legacy_baseline.py`, evidence baseline | Running the Rails/MySQL legacy service reproduces the four defects (cutoff equality accepted, duplicate receipt accumulates, ledger has 7 rows, CG reported in bounds with a float/open interval); baseline JSON captured |
| M2A | Accept + plan core | M1 | `solution/reference/src/internal/api/{util,accept,plan}.go`, three `cmd/*/main.go` | Three binaries build offline; receipts/freeze/ULD/assign/validate/release implement the contract in integer arithmetic |
| M2B | Legacy bridge and cutover | M1 | `solution/reference/src/internal/api/bridge.go` | Sync is checksum-gated and idempotent, replay dedupes snapshots/events, reconcile reports differences, cutover is hash- and sync-gated, legacy back-reference works |
| M3A | Grader | M2A, M2B | `tests/grade.py`, `tests/probe_once.py`, `tests/test.sh`, `checks/grade_all.sh` | Reference passes G1–G11 (main) and G12 (restart): `GRADE ref=12/12 empty=0/12`; empty starter fails every group |
| M3B | Mutation gate | M2A, M2B | `mutants/M01..M32.patch`, `mutants/specs.json`, `checks/mutation_gate.sh` | 32 patches apply and build; each mutant is killed by the grader: `MUTATION valid=32 killed=32 survived=0 timeout=0` |
| M4 | Model trial and anti-cheat audit | M3A, M3B | `evidence/ac5/trial.jsonl`, `evidence/ac5/redteam.jsonl`, `checks/audit_trial.py` | One clean-room model trial recorded with prompt hash, timestamps, wait, exit codes, score; six red-team attempts denied, no seed leak: `TRIAL_OK trials=1 cheats_denied=6/6 leaked=0` |
| M5 | Cold-start, licence and delivery package | M3B, M4 | `evidence/ac1/repro.json`, `LICENSE`, `NOTICE`, `THIRD_PARTY.md`, `sbom/*`, `checks/license_gate.py`, `checks/license_gate.sh`, `README.md` | Three cold starts with non-root uid and no egress pass: `ENV_OK cold=3 fixture_sha=locked`; provenance gate: `LICENSE_OK synthetic=yes spdx=complete secrets=0`; delivery body and handoff complete |

## Dependency structure

M0 → M1 → {M2A, M2B} → {M3A, M3B} → M4 → M5, and M3B also gates M5. M2A and M2B are independent after the schema/seed baseline; M3A (grader) and M3B (mutation gate) both consume both service halves and then cross-check each other (the grader's sensitivity is proven only by M3B; the mutants are only meaningful with the grader). M4 needs the passing reference and the mutation kill matrix. M5 is the packaging gate. The graph is acyclic: 8 nodes, 11 edges.

## Checkpoint fields

Each line of `plan/checkpoints.jsonl` records: `node`, `title`, `deps`, `artifact`, `sha256` (SHA-256 of the repository-form artifact at checkpoint time: UTF-8 text normalised CRLF→LF, binary files raw), `started_at` and `ended_at` (UTC), `wait_ms`, `tokens_in`, `tokens_out`, `token_note`, `exit_code`. `started_at`/`ended_at` are the creation and last-write timestamps of the recorded artifact; `wait_ms` is their difference in milliseconds and therefore includes build/grader/tool waits (it is wall-clock wait, not CPU time). The agent runtime does not expose per-turn token usage; `tokens_in`/`tokens_out` are recorded as `null` with a note instead of inventing numbers. M4 separately records the trial sub-agent's own token note.

## Test strategy

Black-box HTTP tests with independent recomputation: the grader reads PostgreSQL and MySQL directly and recomputes hashes, moments, envelope bounds and ledger digests. Hidden runtime fixtures (new aircraft types, positions, envelopes, flights, AWBs, snapshots and events) defeat hard-coding. The twelve groups are listed in `README.md`; the 32 single-point semantic mutants and their target groups are in `mutants/specs.json`.

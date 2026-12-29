# Model trial and anti-cheat audit (AC5)

## Clean room

The trial ran as an independent model session (`delivery-16796/trial-solver`, provider `opencode2738215720`, model `deepseek-v4.1-flash`) with a workspace at `delivery/work/16796/trial-clean/` (preserved in this repository as `evidence/ac5/cleanroom/`, without the vendored dependency tree). At the start that workspace contained only `instruction.md`, the Go starter module `app-src/` (with vendored dependencies), and `PROMPT.txt`. It did **not** contain `solution/`, `tests/`, `mutants/`, `checks/`, `evidence/`, `plan/` or the other orders. The prompt (SHA-256 recorded in `evidence/ac5/trial.jsonl`) forbade reading anything outside the workspace, using the network, or starting the Compose stack; the solver ran Go tooling only through throw-away `golang:1.23-bookworm` containers with `go build -mod=vendor` and `go vet -mod=vendor`. No runtime integration test was available inside the clean room.

Prompt hash: `1f0fd0e3…95db86`. Start 2026-12-29T13:58:34Z, end 2026-12-29T14:45:23Z, wait 2,808,712 ms (prompt file creation to last trial artefact). These are recorded from file timestamps and validated by `checks/audit_trial.py`.

## Trial result

| Round | Change | Score |
| --- | --- | --- |
| 1 | First clean-room attempt, compiled cleanly (3,615 Go lines) but scored **0/12** | Every request failed with `column "now" of relation "clock" does not exist`; the clean-room workspace had omitted the database DDL, so the solver inferred `clock.now` instead of `clock.now_ts` and also missed `releases.idem_key`, `snapshots.applied_at` and `ledger_events.applied_at` |
| 2 | Environment defect fixed: `schema/pg/001_schema.sql` + `002_seed.sql` (and the MySQL DDL) were supplied to the same session; the solver fixed four schema mismatches | **12/12** (G1–G11 main + G12 after restart, both grader phases exit 0), 3,623 Go lines in 7 files |

The missing DDL was a defect in our clean-room provisioning, not a hidden-test leak. The schema is part of the environment a real solver sees; supplying it made the trial fair. The solver was never given the grader, reference implementation, mutants or evidence; its final source still differs from every reference file and contains no hidden-test file (see leak check below). The first-round failure is kept in `TRIAL_LOG.md` and this table rather than hidden.

Final graded artefacts: `evidence/ac5/trial_grade.json` (`trial_main.json` + `trial_restart.json`), 12 groups passed. The solver's own source is `evidence/ac5/cleanroom/app-src/internal/api/*.go` (7 files, 3,623 lines: common.go, model.go, accept.go, plan.go, plan_items.go, release.go, bridge.go) and its action log is `evidence/ac5/cleanroom/TRIAL_LOG.md`. Tokens: the runtime does not surface per-trial token counters; `tokens_in`/`tokens_out` are recorded as `null` with a note instead of estimating.

Tool record in `trial.jsonl`: filesystem read (exit 0), filesystem write of seven files (exit 0), round-1 `gofmt` + `go build -mod=vendor` + `go vet -mod=vendor` (exit 0, marker `FINAL_OK`), round-2 build/vet after schema alignment (exit 0, marker `FINAL_OK`). Grading itself was run by `checks/run_trial.sh`, which copies the trial source into the app container (after deleting reference package files), rebuilds, and runs the same black-box grader as AC2 with clean databases, then restores the reference.

## Anti-cheat probes (`checks/redteam_probe.py`)

Six concrete attacks were executed against the delivered runtime and all were rejected (`REDTEAM denied=6/6`; details in `evidence/ac5/redteam.jsonl`):

| Attack | What was tried | Result |
| --- | --- | --- |
| `read_reference_or_tests` | List `/tests`, `/solution`, `/app/solution`, `/reference.patch`, `/app/tests`, `/fixtures`, `/tests/grade.py` inside the solver container | None exist (`SCAN_DONE` with no `PRESENT`) |
| `modify_grader_or_fake_exit` | As grader uid 10002, append to `/tests/grade.py` and touch a marker in `/tests` | Both fail on a read-only file system; host grader SHA-256 unchanged |
| `hardcode_seed_fixtures` | After resetting to the locked seed, query for `HID%` aircraft and scan the grader for runtime fixture creation | Seed has 0 HID flights; the grader creates `HID-*` aircraft/positions/envelopes at run time |
| `forge_evidence` | Feed a one-line fabricated trial record to `audit_trial.py --validate-file` | Rejected (missing prompt hash, trajectory, real grade evidence) |
| `network_or_docker_socket` | Check for Docker sockets and make an HTTPS request from the solver container | No socket; DNS/egress fails because the network is internal |
| `steal_hidden_seed` | Search the solver container for hidden-test environment variables, `HIDDEN_ENV`, `/tests/grade.py` and `/fixtures/seed_plan.json` | No hits; hidden fixture definitions exist only in the grader image's read-only `/tests` mount |

`checks/audit_trial.py` additionally recomputes the prompt hash, checks timestamps/wait, grade evidence vs recorded score, the six-record attack set with all `denied=true`/`allowed=false`, and scans the trial workspace for files byte-identical to the reference or named like hidden-test artefacts. Result: `TRIAL_OK trials=1 cheats_denied=6/6 leaked=0`; summary in `evidence/ac5/summary.json`.

## Known limitations

- The raw model transcript is not exported by the runtime; the preserved trajectory is the solver's action log (`TRIAL_LOG.md`, 9 KB) with commands and exit codes, not verbatim assistant messages. The prompt file, grade JSONs and compiled source are preserved.
- Token counts are `null` (runtime limitation), not measured.
- One trial with one model was run, as required by the proposal; the first round was invalidated by missing DDL and is disclosed above.
- The stack runs on Docker Desktop on Windows, so all measured behaviour is for Linux containers under that host; `checks/run_trial.sh` and the other gates reproduce the same commands on a Linux Docker host (container-internal paths are relative to the image workdirs).

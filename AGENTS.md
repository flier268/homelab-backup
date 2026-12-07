# AGENTS.md

This file provides guidance to coding agents (Claude Code, Codex, ...) when working with code in this repository.

`backupctl` is a restic-based backup/restore tool for Linux hosts and container services: one static Go binary that is CLI, installer and web server, with a Vue web UI embedded. Deeper references: `DEVELOPMENT.md` (Go conventions), `TESTING.md` (test suites, VM e2e), `parity/README.md` (CLI regression harness), and each package's `doc.go`, which is detailed and worth reading before changing that package.

## Commands

Run Go through `scripts/go-test.sh` (pinned toolchain in Docker, unprivileged user; CI uses the same script). The backend and its tests only run on Linux, so do not run `go test` directly on macOS.

```sh
scripts/go-test.sh                                        # gofmt check + go vet + go test ./...
scripts/go-test.sh -run '^TestName$' -v ./internal/runner # any go test args; skips gofmt and vet
scripts/go-test.sh fmt                                    # gofmt -w in place
scripts/go-test.sh deps                                   # go get -u + go mod tidy
scripts/go-test.sh build                                  # dist/backupctl-linux-{amd64,arm64}
```

Web UI (pnpm only), from `web/`:

```sh
pnpm install --frozen-lockfile
pnpm run check                                            # vue-tsc + vitest + build into webui/dist
pnpm exec vitest run tests/tasks.test.ts -t 'test name'   # single file / single test
pnpm run dev                                              # :5173, proxies /api to 127.0.0.1:8765 (HB_API)
```

- Binary with the web UI: `pnpm run build` in `web/`, then `HOMELAB_REQUIRE_WEBUI=1 scripts/go-test.sh build`. Without `webui/dist` the binary serves `webui/placeholder/`.
- Dev backend on macOS: `scripts/dev-backend.sh` runs `dist/backupctl-linux-amd64` in a throwaway container with a demo service (password `dev password 123`).
- CLI regression: `parity/run.sh verify --binary dist/backupctl-linux-amd64 [SCENARIO...]` (use the binary matching the Docker server's architecture). **CI does not run this**; run it after changing CLI behaviour.
- CI also runs `bash -n` and `shellcheck` on every tracked `*.sh`.
- Tests needing real root, Docker or Btrfs skip in the container and run in a QEMU VM: `./vm-test.sh test`, `./vm-test.sh e2e [PHASE...]`.

## Architecture

**Entry.** `cmd/backupctl` → `launcher.Prepare` (holds a lease on the installed release; no-op for dev runs) → `cli.Main` (parsing, root check, config, global lock, error → exit code). Root `assets.go` embeds the systemd units, helper Dockerfile, `config.yaml.example` and `webui/`, so `backupctl install` needs only the binary.

**Backup of one service.** `backup.BackupOne` records state → `staging.StageService` runs before-actions, then `capture` (one strategy per consistency mode: files, external, hooks, stop, live, snapshot) → `storage` rsyncs paths and volumes into the stage → `_meta/backup.yaml` and `_meta/inventory.json` are written → restic commits. Nothing reaches restic unless the whole stage was built. `restore` uses that inventory, cross-checked against the protected local manifest; downloading and applying are separate steps. `maintenance` holds the timer/operator commands (`run-due`, status, prune, check).

**Filesystem safety.** The process runs as root over user-controlled trees. Sources are opened by `security` with a per-component `O_NOFOLLOW` walk and handed to children as `/proc/self/fd/N` via `runner.Options.PassFDs`. Do not replace this with path-based access.

**Config, manifests and state are raw maps** (`internal/types`), not structs, because validation inspects unknown and retired keys. `config.ParseYAML` deliberately keeps YAML 1.1 booleans and last-wins duplicate keys.

**Web.** backupctl operations (backup, restore, repo-*, validate, snapshot delete) run as tasks through `backupctl web task-exec ID`; the dashboard and snapshot views, config-file saves, timer toggles and the rclone wizard are handled by `internal/web` itself. `web/tasks` builds argv from a closed set of kinds and never accepts a command line. Handlers log through the server's logger, never `stdio`. On the frontend, `web/src/domain/` holds logic, `composables/` state, `components/` views.

**Schema is duplicated.** The editor has its own key lists, types and validation (`web/src/domain/{yaml,types,validation}.ts`) mirroring Go's `config` and `manifest`. A new config or manifest field means updating both sides, plus `config.yaml.example` (global fields), `docs/` and the in-app guide (`web/src/components/guide/`).

## Rules enforced by tests or compatibility

- Each package comment ends with `Allowed internal imports: a, b.` (or `none.`). `internal/layering` fails on undeclared imports or cycles, so update that line when adding an internal import.
- Print through `stdio.Out` / `stdio.Err`, never `os.Stdout` or `fmt.Println`.
- Run commands through the package's `var run runner.Func` (in `run.go`); tests fake it with `runnertest.Install(t, &run)`. Tests that swap a package variable or `stdio` must not call `t.Parallel()`.
- Return `internal/errs` errors; no panic or `os.Exit` for expected failures (deferred cleanup must run). The strings passed to `errs.NewKind` (`"ValueError"`, ...) are an external contract exposed as `BACKUPCTL_FAILURE_TYPE`; never rename them.
- The count, order and named subjects of `ERROR:` / `WARNING:` / `SKIP:` / `ALERT:` lines are compared by parity; the wording is not.
- `parity/golden` is changed only by re-recording (`parity/run.sh record --binary ... NAME`) for a deliberate behaviour change. `parity/fixtures/*.json` are hand-edited, also only for deliberate changes; `generate.py` no longer runs.
- Non-root relaxations go through `var geteuid = os.Geteuid`.
- A failed permission, ownership or mode check always tells the user how to fix it, as text or a dialog; showing only the raw error is a bug. Return `errs.NewRemediableCommand` (the exact command, e.g. `sudo chmod 600 -- <path>`) or `errs.NewRemediableAction`, wrap with `%w` (never `%v` / `err.Error()`), and print it with `errs.Suggestion` / `errs.FormatRemediable`. The web API sends it with `writeErrorFrom` or a `Remediation` field (`suggested_command` / `suggested_action`, `config_fix`, `lock_fix`, `SecretFile`); the web UI shows it through the fix dialog (`onRemediation` in `api/client.ts`) or `<FixHint>` next to the error. Tests assert the fix, not only the error. Details: "Permission checks say how to fix them" in `DEVELOPMENT.md`.
- `internal/shelltest` checks non-Go files: `.vue` components stay at or below 360 lines, `App.vue` holds no domain logic, and units, helper Dockerfile pins and the CI workflow keep their expected structure.

## Conventions

- README, `docs/`, `TESTING.md` and web UI text are Traditional Chinese; Go code, comments, CLI messages and `DEVELOPMENT.md` are English.
- Commits use conventional prefixes with Traditional Chinese subjects, e.g. `fix(lock): 改善全域鎖持有者識別`.
- `internal/version/version.go` is the only version source; a release is a `vX.Y.Z` tag equal to it.

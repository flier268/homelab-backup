# Development conventions

How the Go code in `cmd/backupctl` and `internal/` and the Web UI in `web/` and
`webui/` are organised, built, and tested. User-facing documentation lives in
`README.md` and `docs/`; `TESTING.md` (Traditional Chinese) covers the test
suites, the parity harness and the VM end-to-end tests.

## Running tests and builds

```sh
scripts/go-test.sh                                  # gofmt check, go vet ./..., go test ./...
scripts/go-test.sh -run TestRun -v ./internal/runner # any go test arguments (no vet)
scripts/go-test.sh fmt                              # gofmt -w in place
scripts/go-test.sh build                            # dist/backupctl-linux-{amd64,arm64}, static
HOMELAB_REQUIRE_WEBUI=1 scripts/go-test.sh build    # fail if webui/dist is missing
parity/run.sh verify --binary dist/backupctl-linux-amd64
```

`scripts/go-test.sh` is the only supported way to run Go. It runs a pinned
`golang` image plus rsync, git, acl and attr, as an unprivileged user with a
private `TMPDIR`, and feeds the tree in over a tar pipe (no bind mounts). CI
runs the same script. Do not add a dependency without a reason in the PR.

## Web UI development

`backupctl web serve` serves the files embedded via `assets.go` (`WebUI`) from
`webui/`:

- `webui/placeholder/` is committed: a fallback page saying the build has no web
  UI, so Go builds and tests never need Node.
- `webui/dist/` is the built web app (`pnpm run build` in `web/` copies it there
  with `web/scripts/copy-to-webui.mjs`). It is gitignored; release builds
  require it.

```sh
cd web
pnpm install --frozen-lockfile
pnpm run dev      # http://localhost:5173, proxies /api to backupctl web serve
pnpm run check    # typecheck (vue-tsc), Vitest suite, and production build -> webui/dist/
```

To build a Linux binary with the web app embedded, run `pnpm run build` in
`web/`, then run `HOMELAB_REQUIRE_WEBUI=1 scripts/go-test.sh build` from the
repository root. The resulting `dist/backupctl-linux-<arch>` binaries can be
installed on a target host with `sudo ./backupctl-linux-<arch> install`.

`pnpm run dev` proxies `/api` to `http://127.0.0.1:8765` (override with `HB_API`).
Because the proxy preserves the browser's `Host` header and the server refuses
unknown hosts (HTTP 421), add the dev server to `/etc/homelab-backup-web/web.yaml`
on the machine running the server:

```yaml
trusted_hosts: [localhost:5173]
```

The backend only runs on Linux. On macOS or another OS, `scripts/dev-backend.sh`
runs `dist/backupctl-linux-amd64` inside a throwaway Debian container with
restic, rclone, an initialised local repository, a demo service, and password
`dev password 123` (`--task-backend=child` on `127.0.0.1:8765`; `Ctrl-C` removes
the container). Set `HB_DEV_DLV` to a `linux/amd64` Delve binary to debug under
Delve on port 2345 (with `-gcflags='all=-N -l'`, without `-trimpath`). For a
remote Docker host reached over SSH, `scripts/dev-tunnel.sh` forwards both
ports.

VS Code (`.vscode/`): the task `"dev: backend + web dev server"` starts the
tunnel, the backend and Vite; the launch configuration `"full stack: debug
backend + Chrome"` debugs the Go server and the web app together. Go tests
only run on Linux, so on macOS the editor type-checks as `GOOS=linux` and
the `"go: test"` tasks run them in Docker.

## Package boundaries

Each `internal/<pkg>` has a package comment (usually `doc.go`) that ends with
`Allowed internal imports: a, b, c.` (or `none.`). `internal/layering` fails
when a package's imports do not match that line or when the declared graph
has a cycle. Change the line deliberately, in the package comment, and keep
the line exactly parseable.

The shared leaves are:

- `errs` (error kinds, exit and interrupt errors)
- `stdio` (stdout/stderr)
- `shlex`
- `runner` (running commands, `CommandError`, `FailureSummary`)
- `version`

## Output

Print through `stdio.Out` / `stdio.Err`, never `os.Stdout` / `fmt.Println`.
Tests capture output with `t.Cleanup(stdio.Swap(&out, &errOut))`. Use
`shlex.Quote` / `shlex.Join` for anything the operator may copy into a shell
and `errs.Quote` for names inside messages.

Messages must be readable English and name the file, service, unit or action
they are about. Keep the `ERROR:`, `WARNING:`, `SKIP:` and `ALERT:` prefixes,
their count and their order: the parity harness compares those, and the
subjects mentioned, not the wording (`parity/README.md`). Never print an error
kind name (`errs.KindOf(err).Name()`) to the operator. The only places a kind name
leaves the process are the `BACKUPCTL_FAILURE_TYPE` variable that `on_failure`
actions receive (scripts may branch on it) and `BACKUPCTL_DEBUG=1` output.

## Running commands and faking them

Each package that runs commands has a `run.go`:

```go
// run is replaced by tests; see package runner.
var run runner.Func = runner.Run
```

It calls `run(argv, runner.Options{...})`. The zero `Options` runs the
command with a `+ cmd` echo line, captures its output and fails on a non-zero
exit. The fields are `Dir` (working directory), `Env` (a complete
environment; `runner.Environ()` copies the current one), `NoCheck` (a non-zero
exit is not an error), `Capture` (return the output instead of replaying
it), `PassFDs` (descriptors the child inherits), `Quiet` (no echo line) and
`Timeout`.

For `PassFDs`, write the argv with `fmt.Sprintf("/proc/self/fd/%d/", fd)` and
`PassFDs: []int{fd}`. The runner renumbers each path to the child's
descriptor and rejects a path whose descriptor is not passed.

Tests use the fake from `runner/runnertest`:

```go
func TestSnapshotsFailure(t *testing.T) {
	fake := runnertest.Install(t, &run) // restored on cleanup
	fake.Push(runner.Result{Stdout: "[]"}, nil)
	fake.Push(runner.Result{}, &runner.CommandError{Cmd: []string{"restic", "forget"}, ReturnCode: 1})
	err := forget(cfg, m)
	if _, ok := runner.AsCommandError(err); !ok { t.Fatal(err) }
	want := [][]string{{"restic", "snapshots", "--json"}, {"restic", "forget"}}
	if !reflect.DeepEqual(fake.Argvs(), want) { t.Fatal(fake.Argvs()) }
	// fake.Calls[i].Opts and .ChildArgv (fd paths as the child sees them)
}
```

The script is consumed in order. After that `fake.Handler` answers if it is
set. Without a Handler an extra call fails the test. A fake with nothing
pushed always succeeds with an empty `Result`. Tests that install a fake, swap
`stdio` or replace any other package variable must not call `t.Parallel()`.
Other seams follow the same pattern: one package variable per replaced
dependency (for example `var geteuid = os.Geteuid`). Add a seam only together
with a test that uses it.

## Errors and exit codes

`internal/errs` defines the error kinds that control flow depends on:
`errs.Invalid` (bad input or configuration), `errs.Failed` (an operation that
could not complete), `errs.OS` with `errs.NotFound`, `errs.Exists`,
`errs.Permission` and `errs.NotDir`, and the two request kinds
`errs.ExitRequest` and `errs.UserInterrupt`. Construct with `errs.Invalidf`,
`errs.Failedf`, `errs.Errorf(kind, ...)`, `errs.FromOS` for OS errors and
`errs.Exit` / `errs.Die` for a requested exit; a package that needs its own
kind declares it with `errs.NewKind(externalName, parent)`. Test a category
with `errs.Is(err, errs.Invalid)`. Batch loops that collect an error and go on
match `errs.Recoverable`, which an exit request or an interrupt never is. The
package comment explains the rules.

The string given to `errs.NewKind` is the kind's external name, a
compatibility contract: it is the `BACKUPCTL_FAILURE_TYPE` value that
`on_failure` actions receive and the kind shown by `BACKUPCTL_DEBUG=1`, and
the parity fixtures record it (`ValueError` for `errs.Invalid`, `RuntimeError`
for `errs.Failed`, `CommandError`, `ActionTimeoutError`, ...). Rename Go
identifiers freely, never those strings; `TestExternalNames` in
`internal/errs` pins the table. Return errors; never panic or call
`os.Exit` for expected failures, so deferred cleanup still runs.

`cli.Main` turns the returned error into an exit status:

- `upgrade` errors print `ERROR: <message>` and exit 1.
- An unreported `runner.CommandError` gets the full failure report and exits
  with its return code (1 if that is 0).
- SIGINT prints `ERROR: interrupted by user` and exits 130.
- An `errs.Exit` / `errs.Die` error exits with its code (and prints its
  message, if any).
- Any other error prints `ERROR: <message>` (with a suggested fix when it
  carries one) and a hint about `BACKUPCTL_DEBUG=1`, then exits 1. With
  `BACKUPCTL_DEBUG=1` it also prints the kind, the cause chain and notes.
- Other exit codes: 2 for a stale `status`, 75 when `config export` or
  `config import` cannot tell whether it published.

## Permission checks say how to fix them

Design rule: every failed permission, ownership or mode check tells the user
how to fix it, with text or a dialog. A bare "mode 0644 is not allowed" is a
bug. Keep the fix intact all the way from the check to the screen:

- **The check** returns `errs.NewRemediableCommand(message, argv...)`, with
  the exact command (`sudo chmod 600 -- <path>`, quoted by `shlex.Join`), or
  `errs.NewRemediableAction(message, action)` when no single command is safe.
  `internal/security` already does this for control files and directories.
- **Wrapping** uses `%w`, never `%v` or `err.Error()`, so `errs.Remediation`
  still finds the fix.
- **CLI output**: `cli.Main` prints the fix for a returned error. Warnings
  and per-item errors that are printed and not returned append it with
  `err.Error() + errs.Suggestion(err)`, or use `errs.FormatRemediable`.
- **Web API**: an error answer uses `writeErrorFrom(w, status, prefix, err)`,
  which adds `suggested_command` / `suggested_action` (`Remediation`) next to
  `error`. A status field that reports a failed check carries the fix beside
  it: `SecretFile` embeds `Remediation`, and `config_error` / `lock_error`
  come with `config_fix` / `lock_fix`. Check a secret file the same way the
  CLI reads it (`Private` where the CLI requires it), so the page shows the
  problem before a backup or a notification fails.
- **Web UI**: a refused request carrying a fix opens the "需要調整擁有者或權限"
  dialog with a copy button (`onRemediation` in `api/client.ts`, installed in
  `main.ts`; background polls are left to the page). An error shown on a page
  puts `<FixHint :remediation="...">` next to it. Never show only the raw
  error.

Tests pin the fix, not only the error: assert the `suggested_command` (Go) or
that the command text is rendered (Vitest).

## Root and non-root

Every `geteuid() != 0` relaxation goes through a package variable
(`var geteuid = os.Geteuid`) so tests can simulate root. Tests run
unprivileged in `scripts/go-test.sh` and in CI. A test that really needs root
starts with:

```go
if os.Geteuid() != 0 { t.Skip("requires root") }
```

A test of a non-root relaxation skips when run as root. The VM end-to-end
tests run the unit tests as real root and as an unprivileged user.

## Files and tests

- One Go file per area inside a package; unit-test fixtures go in
  `internal/<pkg>/testdata/`.
- Golden data under `parity/` and `parity/fixtures/` is frozen reference data.
  Go tests may read it and must not rewrite it; change it only for a
  deliberate behaviour change (`parity/README.md`).
- Assert on the error kind, the outcome and the subject a message names, not
  on its full sentence, unless the exact text is part of the behaviour.

## Releases

`internal/version/version.go` (`Version`) is the single source of truth. To
release, change it, merge once CI is green, then push a `vX.Y.Z` tag equal to
`Version`. The `release` job of `.github/workflows/ci-release.yml` runs only
for tags and only after every other job passed. It refuses a tag that differs
from `Version` or from the built binary's `--version`, builds the two static
binaries with the tested web app embedded, and publishes a GitHub Release with
generated notes and these assets: `backupctl-linux-amd64`,
`backupctl-linux-arm64`, `SHA256SUMS` (both binaries) and `VERSION` (the
version number, read by `backupctl upgrade`). Ordinary pushes and pull requests run CI only. Each binary is a complete installer
(`sudo ./backupctl-linux-amd64 install`); the user-facing steps are in
`README.md`, and upgrade/rollback notes for older versions are in
`docs/migration.md`.

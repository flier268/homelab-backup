# Go port conventions

> **Historical.** The port is complete. This page records the rules the port
> followed, including its Python-to-Go mapping tables. The conventions that
> remain true for day-to-day work are in `DEVELOPMENT.md` at the repository
> root; read that instead.

> **Parity level changed after phase 1.** Read "Parity level: behaviour, not
> text" in `PLAN.md` first. Where this page asks for Python's exact message
> text, class names in output, or byte-identical JSON, that no longer
> applies: match behaviour and write short idiomatic Go.

Every phase follows these, on top of the rules in `PLAN.md`.

## Running tests and builds

```sh
scripts/go-test.sh                                  # gofmt check, go vet ./..., go test ./...
scripts/go-test.sh -run TestRun -v ./internal/runner # any go test arguments (no vet)
scripts/go-test.sh fmt                              # gofmt -w in place
scripts/go-test.sh build                            # dist/backupctl-linux-{amd64,arm64}, static
```

That script is the only supported way to run Go. It runs a pinned
`golang:1.27.4-trixie` image plus rsync, git, acl and attr, as uid 10001 with
a private `TMPDIR`, and feeds the tree in over a tar pipe (no bind mounts).
CI runs the same script. Do not add a dependency without justifying it in the
PR. YAML and cron libraries need fixture diffs against Python (`PLAN.md`).

## Package boundaries

Each `internal/<pkg>` has a package comment naming the Python module(s) it
replaces and ending with `Allowed internal imports: a, b, c.` (or `none.`).
`internal/layering` fails when the imports don't match that line or when the
declared graph has a cycle. To change the line, show that the Python import
graph allows the change.

The shared leaves are:

- `errs` (Python exception classes)
- `stdio` (stdout/stderr)
- `shlex`
- `runner` (exec, `CommandError`, `FailureSummary`, `common.py` leaves)
- `version`

## Output

Print through `stdio.Out` / `stdio.Err`, never `os.Stdout` / `fmt.Println`.
Tests capture output with `t.Cleanup(stdio.Swap(&out, &errOut))`. Prefixes and
wording must match the Python output byte for byte. Get quoting from
`shlex.Quote` / `shlex.Join` and Python `repr()` from `errs.PyRepr`.

## Running commands and faking them

Each package that runs commands has a `run.go`:

```go
// run is replaced by tests; see package runner.
var run runner.Func = runner.Run
```

It calls `run(argv, runner.Options{...})`. The Python keyword arguments map
to `Options` fields:

| Python | `Options` |
|---|---|
| `check=False` | `NoCheck: true` |
| `capture=True` | `Capture: true` |
| `cwd=` | `Dir` |
| `env=` | `Env` (a complete map; `runner.Environ()` is `os.environ.copy()`) |
| `pass_fds=` | `PassFDs` |
| direct `subprocess.run(...)` (no `+` line) | `Quiet: true` |

For `pass_fds`, write the argv as Python does, with
`fmt.Sprintf("/proc/self/fd/%d/", fd)` and `PassFDs: []int{fd}`. The runner
renumbers each path to the child's descriptor and rejects a path whose
descriptor is not passed. Where Python takes a `run=` parameter, take a
`runner.Func`.

Tests use the fake (Python's `mock.patch.object(module, 'run', ...)`):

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
set. Without a Handler, an extra call fails the test, just as an exhausted
`side_effect` list fails in Python. A fake with nothing pushed always succeeds
with an empty `Result` (plain `return_value`). Tests that install a
fake, swap `stdio` or patch any other package variable must not call
`t.Parallel()`. Other package-level seams follow the same pattern, one
variable per Python `mock.patch` target (for example
`var geteuid = os.Geteuid`).

## Errors and exit codes

The Python class of an exception is observable. `cli.main` prints
`ERROR: <ClassName>: <message>`, call sites catch by class, and subclassing
matters. Package `errs` models this. Return errors; never panic or call
`os.Exit` for expected failures.

| Python | Go |
|---|---|
| `raise ValueError(msg)` | `return errs.Value("...%s", x)` |
| `raise RuntimeError(msg) from err` | `return errs.Errorf(errs.RuntimeError, "...: %w", err)` |
| custom class `class DocsError(RuntimeError)` | `var DocsError = errs.NewKind("DocsError", errs.RuntimeError)`; `errs.New(DocsError, msg)` |
| `RemediableValidationError(msg, suggested_command=...)` | `errs.NewRemediableCommand(msg, "sudo", "chmod", ...)` / `errs.NewRemediableAction(msg, action)` |
| `CommandError` (a `RuntimeError`) | `*runner.CommandError`, from `runner.Run` |
| `OSError` / `FileNotFoundError` | wrap Go OS errors with `errs.FromOS(err)` where the message can reach the user |
| `except ValueError as err:` | `if errs.Is(err, errs.ValueError) { ... }` |
| `except (OSError, ValueError):` | `errs.Is(err, errs.OSError) \|\| errs.Is(err, errs.ValueError)` |
| `except Exception:` | `errs.Is(err, errs.Exception)` (false for `SystemExit`) |
| `isinstance(err, CommandError)` | `ce, ok := runner.AsCommandError(err)` |
| `type(err).__name__` | `errs.KindOf(err).Name()` |
| `raise SystemExit(n)` | `return errs.Exit(n)` |
| `raise SystemExit('ERROR: ...')` | `return errs.ExitMessage("ERROR: ...")` (status 1, message on stderr) |
| `die(msg)` | `return errs.Die(msg)` (prints `ERROR: msg`) |
| `try/finally: run_cleanup(f, ctx)` | `defer runner.RunCleanup(&err, ctx, f)` with a named `err` return |
| `add_exception_note(err, note)` | `err = errs.AddNote(err, note)` (message and class unchanged) |

`errs.Is` and `AsCommandError` look at the outermost error that carries a
class, as Python's `except` looks at the raised object and not its
`__cause__`. A plain `fmt.Errorf("...: %w", err)` is transparent and keeps
the inner class. Use it only where Python re-raises the same exception.

Exit codes come from `cli.main`. Phase 5 ports it on top of these types:

- `docs` and `upgrade` errors print `ERROR: <msg>` and exit 1.
- An unreported `CommandError` gets the full failure report, then exits with
  its return code, or 1 if that is 0.
- SIGINT prints `\nERROR: interrupted by user` and exits 130. Go needs
  `signal.Notify` for this.
- `SystemExit` passes through with its code.
- Any other `Exception` prints
  `ERROR: <errs.FormatRemediable(KindOf(err).Name(), err)>` and
  `Run with BACKUPCTL_DEBUG=1 to display a Python traceback.`, then exits 1.
- Other exit codes used: `STALE_EXIT_CODE = 2` (status) and 75 (config_ops).

## Root and non-root

Production code keeps every `os.geteuid() != 0` relaxation exactly where
Python has it, through a package variable (`var geteuid = os.Geteuid`) so
tests can simulate root the way Python patches `os.geteuid`. Tests run
unprivileged in `scripts/go-test.sh` and in CI. A test that really needs root
starts with:

```go
if os.Geteuid() != 0 { t.Skip("requires root (Python: skipUnless geteuid() == 0)") }
```

A test of a non-root relaxation skips when run as root. These tests are the
owner's end-to-end layer (`PLAN.md`, verification layer 3).

## Naming and files

- Name exported Go functions after the Python ones in Go style:
  `stage_service` becomes `StageService` and `_print_command_failure` becomes
  `PrintCommandFailure`. Keep Python names in comments ("ports
  storage.sync_path") so a grep finds both.
- Keep one Go file per Python module where a package merges several
  (`restore/apply.go` for `restore_apply.py`).
- Name a test after the Python test it ports, and keep the case order.
- Unit-test fixtures go in `internal/<pkg>/testdata/`.
- Golden fixtures recorded from Python belong to the parity harness under
  `parity/`. Go tests may read them by relative path and must not rewrite
  them.
- Record deliberate deviations and simplification ideas in
  `docs/go-port/NOTES.md`, not in code changes.

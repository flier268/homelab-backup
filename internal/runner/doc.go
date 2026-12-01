// Package runner replaces the process-execution half of
// homelab_backup/common.py: run, CommandError, _print_command_failure,
// run_cleanup, FailureSummary, plus the leaf constants and format_bytes.
// (die, add_exception_note and format_remediable_error live in package
// errs. GlobalLock, restic_env, clear_stale_restic_locks and load_yaml
// depend on security and are ported later. global_lock_holder is a leaf
// but reads the file GlobalLock writes, so it is ported together with
// GlobalLock; see docs/go-port/NOTES.md.)
//
// # Running commands
//
// Run(argv, Options{...}) behaves like common.run:
//
//   - It prints "+ <shlex-quoted argv>" to stdio.Out first (unless Quiet).
//   - Options{} (check=True, capture=False): output is captured; on success
//     stdout is replayed to stdio.Out and stderr to stdio.Err; on a non-zero
//     exit a *CommandError is returned carrying argv, exit status, cwd,
//     stdout and stderr.
//   - Capture: output is captured and returned in Result, never replayed.
//   - NoCheck without Capture: the child inherits the real stdin, stdout and
//     stderr; a non-zero exit is returned in Result.ReturnCode.
//   - The child always inherits stdin (Python does; Go's default would be
//     /dev/null).
//   - Captured text gets Python's universal-newline translation
//     ("\r\n" and "\r" become "\n"), as with subprocess.run(text=True).
//   - A child killed by signal N has ReturnCode -N, like Python.
//   - If the program cannot be started, the error is the OSError Python
//     would raise (FileNotFoundError "[Errno 2] No such file or directory:
//     'restic'"), not a CommandError. The "+" line has already been printed.
//   - Env nil inherits the environment; a non-nil map is the complete
//     environment, and argv[0] is looked up on that map's PATH, as Python's
//     subprocess does.
//
// Known, deliberate differences: invalid UTF-8 in captured output is kept
// as bytes instead of raising UnicodeDecodeError; the "+" line is written
// unbuffered, so it can no longer appear after the child's output in a
// journal as Python's block-buffered stdout sometimes did.
//
// # Passing file descriptors
//
// Python passes pass_fds=(fd,) and writes f'/proc/self/fd/{fd}' in argv,
// which works because the child keeps the same number. In Go the child sees
// passed descriptors as 3, 4, ... So write argv exactly as the Python code
// does, with the parent's descriptor number, and list the descriptors in
// Options.PassFDs:
//
//	src := fmt.Sprintf("/proc/self/fd/%d/", fd)
//	_, err := run([]string{"rsync", "-aHAX", src, dst + "/"}, runner.Options{PassFDs: []int{fd}})
//
// Run rewrites every "/proc/self/fd/<n>" in argv (as a whole argument or a
// prefix such as "/proc/self/fd/7/payload") to the number the child sees.
// Mentioning a descriptor above 2 that is not in PassFDs is an error, so a
// forgotten PassFDs entry fails loudly instead of reading the wrong file.
// The "+" echo line and CommandError.Cmd show argv as the caller wrote it
// (parent numbers, as Python prints); Result.ChildArgv and
// runnertest.Call.ChildArgv show what the child received. Run duplicates
// each descriptor for the child, so the caller keeps ownership and must keep
// it open until Run returns.
//
// # Substituting a fake in tests
//
// Every package that runs commands declares, in a file named run.go,
//
//	// run is replaced by tests; see package runner.
//	var run runner.Func = runner.Run
//
// and calls run(...) instead of runner.Run(...). This is the Go form of
// Python's mock.patch.object(module, 'run'): each package can be faked
// independently. Tests install a fake with runnertest.Install, which swaps
// the variable and restores it on cleanup:
//
//	fake := runnertest.Install(t, &run)
//	fake.Push(runner.Result{Stdout: "abc\n"}, nil)       // next call's result
//	fake.Push(runner.Result{}, &runner.CommandError{...}) // then a failure
//	... call the code under test ...
//	fake.Calls[0].Argv // []string{"restic", ...}
//
// Functions that Python gives an explicit run= parameter (for example
// security.docker_mount_users) take a runner.Func parameter instead.
// Tests that install a fake or swap stdio must not call t.Parallel.
//
// Allowed internal imports: errs, shlex, stdio.
package runner

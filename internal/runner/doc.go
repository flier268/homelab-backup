// Package runner runs external commands for backupctl: Run, CommandError,
// PrintCommandFailure, RunCleanup and FailureSummary, plus a few leaf
// constants and FormatBytes. Run echoes the command and captures or inherits
// its output.
//
// # Running commands
//
// Run(argv, Options{...}) behaves as follows:
//
//   - It prints "+ <shlex-quoted argv>" to stdio.Out first (unless Quiet).
//   - Options{} (checked, no Capture): output is captured; on success
//     stdout is replayed to stdio.Out and stderr to stdio.Err; on a non-zero
//     exit a *CommandError is returned carrying argv, exit status, cwd,
//     stdout and stderr.
//   - Capture: output is captured and returned in Result, never replayed.
//   - NoCheck without Capture: the child inherits the real stdin, stdout and
//     stderr; a non-zero exit is returned in Result.ReturnCode.
//   - The child always inherits stdin (Go's default would be /dev/null).
//   - Captured text gets universal-newline translation ("\r\n" and "\r"
//     become "\n").
//   - A child killed by signal N has ReturnCode -N.
//   - If the program cannot be started, the error is an OSError-kind error
//     ("[Errno 2] No such file or directory: 'restic'"), not a
//     CommandError. The "+" line has already been printed.
//   - Env nil inherits the environment; a non-nil map is the complete
//     environment, and argv[0] is looked up on that map's PATH.
//
// Invalid UTF-8 in captured output is kept as bytes. The "+" line is written
// unbuffered, so it never appears after the child's output in a journal.
//
// # Passing file descriptors
//
// A child started by Go sees passed descriptors as 3, 4, ..., not under the
// parent's numbers. So write argv with the parent's descriptor number in
// "/proc/self/fd/<n>" and list the descriptors in Options.PassFDs:
//
//	src := fmt.Sprintf("/proc/self/fd/%d/", fd)
//	_, err := run([]string{"rsync", "-aHAX", src, dst + "/"}, runner.Options{PassFDs: []int{fd}})
//
// Run rewrites every "/proc/self/fd/<n>" in argv (as a whole argument or a
// prefix such as "/proc/self/fd/7/payload") to the number the child sees.
// Mentioning a descriptor above 2 that is not in PassFDs is an error, so a
// forgotten PassFDs entry fails loudly instead of reading the wrong file.
// The "+" echo line and CommandError.Cmd show argv as the caller wrote it
// (parent numbers); Result.ChildArgv and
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
// and calls run(...) instead of runner.Run(...). Each package can thus be
// faked independently. Tests install a fake with runnertest.Install, which swaps
// the variable and restores it on cleanup:
//
//	fake := runnertest.Install(t, &run)
//	fake.Push(runner.Result{Stdout: "abc\n"}, nil)       // next call's result
//	fake.Push(runner.Result{}, &runner.CommandError{...}) // then a failure
//	... call the code under test ...
//	fake.Calls[0].Argv // []string{"restic", ...}
//
// Functions that need a fake of their own take a runner.Func parameter
// instead of using the package variable.
// Tests that install a fake or swap stdio must not call t.Parallel.
//
// Allowed internal imports: errs, shlex, stdio.
package runner

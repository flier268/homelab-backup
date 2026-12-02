// Package lock implements the global lock: Acquire, Release and Holder, with
// the retry constants run-due uses.
//
// The global flock on lock_file serialises backup, restore and maintenance.
// Acquire is re-entrant within one process. While held, the file contains
// one line, "pid=<pid> started=<ISO-8601 time with UTC offset>\n", which
// Holder reads back (and earlier releases wrote and read in the same
// format); release truncates it.
//
// Typical use, as cli.main does it:
//
//	l, err := lock.Acquire(path, lock.Options{NonBlocking: nb, Retries: n})
//	if errors.Is(err, lock.ErrBusy) { ... report and return ... }
//	if err != nil { return err }
//	defer l.Release()
//
// Allowed internal imports: errs, security.
package lock

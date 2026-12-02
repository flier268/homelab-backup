// Package lock replaces GlobalLock, global_lock_holder, RUN_DUE_LOCK_RETRIES,
// LOCK_RETRY_SECONDS and lock_retry_sleep from homelab_backup/common.py.
//
// The global flock on lock_file serialises backup, restore and maintenance.
// Acquire is re-entrant within one process. While held, the file contains
// one line, "pid=<pid> started=<ISO-8601 time with UTC offset>\n", which
// Holder (and the Python implementation) read back; release truncates it.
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

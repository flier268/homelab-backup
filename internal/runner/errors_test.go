package runner

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/errs"
)

func TestPrintCommandFailure(t *testing.T) {
	_, errOut := capture(t)
	ce := &CommandError{
		Cmd: []string{"restic", "backup", "a b"}, ReturnCode: 3, Cwd: "/srv",
		Stdout: "out\n", Stderr: "boom\nline2\n\n",
	}
	PrintCommandFailure(ce, "Backup failed for x")
	want := "ERROR: Backup failed for x\n" +
		"ERROR: command exited with status 3\n" +
		"  working directory: /srv\n" +
		"  command: restic backup 'a b'\n" +
		"  stderr:\n    boom\n    line2\n" +
		"  stdout:\n    out\n"
	if errOut.String() != want {
		t.Fatalf("got\n%s\nwant\n%s", errOut.String(), want)
	}
	if !ce.Reported {
		t.Fatal("Reported not set")
	}
}

func TestPrintCommandFailureKeepsNonASCII(t *testing.T) {
	_, errOut := capture(t)
	// Å is C3 85 and 入 is E5 85 A5: the 0x85 byte must not split lines.
	PrintCommandFailure(&CommandError{Cmd: []string{"x"}, ReturnCode: 1, Stderr: "Åsa 入力\u0085next last\n"}, "")
	want := "ERROR: command exited with status 1\n  command: x\n  stderr:\n    Åsa 入力\n    next\n    last\n"
	if errOut.String() != want {
		t.Fatalf("got %q", errOut.String())
	}
}

func TestPrintCommandFailureMinimal(t *testing.T) {
	_, errOut := capture(t)
	PrintCommandFailure(&CommandError{Cmd: []string{"false"}, ReturnCode: 1, Stdout: "  \n"}, "")
	want := "ERROR: command exited with status 1\n  command: false\n"
	if errOut.String() != want {
		t.Fatalf("got %q", errOut.String())
	}
}

func TestAsCommandErrorLooksOnlyAtRaisedError(t *testing.T) {
	ce := &CommandError{Cmd: []string{"x"}, ReturnCode: 2}
	if got, ok := AsCommandError(errs.AddNote(ce, "note")); !ok || got != ce {
		t.Fatal("note wrapper hid the CommandError")
	}
	if _, ok := AsCommandError(errs.Errorf(errs.Failed, "wrapped: %w", ce)); ok {
		t.Fatal("a RuntimeError caused by a CommandError is not a CommandError")
	}
}

func TestRunCleanupWithoutPrimaryRaises(t *testing.T) {
	capture(t)
	var primary error
	cleanup := errs.Failedf("cleanup broke")
	RunCleanup(&primary, "Btrfs snapshot", func() error { return cleanup })
	if primary != cleanup {
		t.Fatalf("primary %v", primary)
	}
	primary = nil
	RunCleanup(&primary, "ok", func() error { return nil })
	if primary != nil {
		t.Fatal("successful cleanup set an error")
	}
}

func TestRunCleanupKeepsPrimaryAndNotes(t *testing.T) {
	_, errOut := capture(t)
	original := errs.Invalidf("primary failure")
	primary := original
	RunCleanup(&primary, "after hook", func() error { return errs.Failedf("hook exploded") })
	if !errors.Is(primary, original) || primary.Error() != "primary failure" || errs.KindOf(primary) != errs.Invalid {
		t.Fatalf("primary replaced: %v", primary)
	}
	note := "after hook cleanup also failed: hook exploded"
	if notes := errs.Notes(primary); len(notes) != 1 || notes[0] != note {
		t.Fatalf("notes %q", notes)
	}
	if errOut.String() != "ERROR: "+note+"\n" {
		t.Fatalf("stderr %q", errOut.String())
	}
}

func TestRunCleanupCommandErrorIsReported(t *testing.T) {
	_, errOut := capture(t)
	primary := errs.Failedf("primary")
	ce := &CommandError{Cmd: []string{"docker", "start", "db"}, ReturnCode: 1}
	RunCleanup(&primary, "service restart", func() error { return ce })
	want := "ERROR: service restart cleanup also failed\n" +
		"ERROR: command exited with status 1\n" +
		"  command: docker start db\n"
	if errOut.String() != want || !ce.Reported {
		t.Fatalf("stderr %q", errOut.String())
	}
	if notes := errs.Notes(primary); len(notes) != 1 ||
		notes[0] != "service restart cleanup also failed: command failed with exit code 1" {
		t.Fatalf("notes %q", notes)
	}
}

func TestRunCleanupSystemExitReplacesPrimary(t *testing.T) {
	capture(t)
	primary := errs.Failedf("primary")
	RunCleanup(&primary, "x", func() error { return errs.Exit(75) })
	if !errs.Is(primary, errs.ExitRequest) {
		t.Fatalf("primary %v", primary)
	}
}

func TestFailureSummary(t *testing.T) {
	_, errOut := capture(t)
	var s FailureSummary
	if s.HasFailures() || s.RaiseIfAny("NONE") != nil {
		t.Fatal("empty summary reported failures")
	}
	s.RecordException("svc-a", errs.Invalidf("bad manifest"), RecordOptions{
		Message:      "ERROR: cannot load service svc-a: {error}",
		SummaryError: "manifest loading failed: bad manifest",
	})
	s.RecordException("svc-b", &CommandError{Cmd: []string{"restic", "backup"}, ReturnCode: 1}, RecordOptions{
		Message:        "ERROR: backup failed for svc-b: {error}",
		CommandContext: "Backup failed for svc-b",
	})
	s.RecordException("svc-c", errs.Failedf("oops"), RecordOptions{
		Message:        "ERROR: backup failed for svc-c: {error}",
		CommandContext: "Backup failed for svc-c",
	})
	s.Append("/srv/x/backup.yaml", "manifest loading failed: nope")
	err := s.RaiseIfAny("BACKUP FAILURES")
	var exit *errs.ExitError
	if !errors.As(err, &exit) || exit.Code != 1 {
		t.Fatalf("RaiseIfAny returned %v", err)
	}
	want := "ERROR: cannot load service svc-a: bad manifest\n" +
		"ERROR: Backup failed for svc-b\n" +
		"ERROR: command exited with status 1\n" +
		"  command: restic backup\n" +
		"ERROR: backup failed for svc-c: oops\n" +
		"\nBACKUP FAILURES\n" +
		"  - svc-a: manifest loading failed: bad manifest\n" +
		"  - svc-b: command failed with exit code 1\n" +
		"  - svc-c: oops\n" +
		"  - /srv/x/backup.yaml: manifest loading failed: nope\n"
	if errOut.String() != want {
		t.Fatalf("got\n%s\nwant\n%s", errOut.String(), want)
	}
}

func TestFormatBytes(t *testing.T) {
	cases := map[float64]string{
		0:                     "0.00 B",
		1023:                  "1023.00 B",
		1024:                  "1.00 KiB",
		1536:                  "1.50 KiB",
		1 << 30:               "1.00 GiB",
		1 << 50:               "1.00 PiB",
		float64(1<<50) * 2048: "2048.00 PiB",
	}
	for in, want := range cases {
		if got := FormatBytes(in); got != want {
			t.Errorf("FormatBytes(%v) = %q, want %q", in, got, want)
		}
	}
	if MinFreeBytes != 1073741824 || RsyncArchive != "-aHAX" {
		t.Fatal("constants changed")
	}
}

func TestDescribeFailureAddsCommandAndStderrTail(t *testing.T) {
	if got := DescribeFailure(errors.New("plain")); got != "plain" {
		t.Errorf("plain: %q", got)
	}
	var lines []string
	for i := 1; i <= 20; i++ {
		lines = append(lines, fmt.Sprintf("line %d", i))
	}
	ce := &CommandError{Cmd: []string{"restic", "backup", ".", "--tag", "x"}, ReturnCode: 3, Stderr: strings.Join(lines, "\n") + "\n"}
	got := DescribeFailure(fmt.Errorf("wrapped: %w", ce))
	if !strings.HasPrefix(got, "wrapped: command failed with exit code 3\ncommand: restic backup (exit status 3)\n…\nline 6\n") ||
		!strings.HasSuffix(got, "line 20") || strings.Contains(got, "--tag") {
		t.Errorf("%q", got)
	}
	got = DescribeFailure(&CommandError{Cmd: []string{"restic", "--json"}, ReturnCode: 1, Stdout: "out\n"})
	if got != "command failed with exit code 1\ncommand: restic (exit status 1)\nout" {
		t.Errorf("%q", got)
	}
}

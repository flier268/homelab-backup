package identity

import (
	"os"
	"os/user"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/flier268/homelab-backup/internal/errs"
)

const invalidMessage = `user must be a local user name or quoted "UID:GID" string`

func TestValidateIdentity(t *testing.T) {
	valid := []string{
		"root", "_x", "a", "backup-user", "a_b-c9", strings.Repeat("a", 32),
		"0:0", "12345:23456", "4294967294:4294967294", "00000000000000000000:007",
	}
	for _, value := range valid {
		got, err := ValidateIdentity(value, "user")
		if err != nil || got != value {
			t.Errorf("ValidateIdentity(%q) = %q, %v", value, got, err)
		}
	}
	invalid := []any{
		"", "Root", "1root", "-x", "a b", "root\n", "0:0\n", "1:", ":1", "1:2:3", "1:-1", "-1:1",
		" 1:1", "1: 1", "+1:1", "٣:٣", strings.Repeat("a", 33), "ro\x00ot", "ünï",
		"4294967295:0", "0:4294967295", "99999999999:1", "1:" + strings.Repeat("9", 4300),
		nil, 0, 1.5, true, []string{"root"}, map[string]any{}, []byte("root"),
	}
	for _, value := range invalid {
		_, err := ValidateIdentity(value, "user")
		if err == nil || err.Error() != invalidMessage || !errs.Is(err, errs.ValueError) {
			t.Errorf("ValidateIdentity(%#v) error = %v", value, err)
		}
	}
}

func TestValidateIdentityFieldName(t *testing.T) {
	_, err := ValidateIdentity(nil, "actions.backup.before[0].run_as")
	want := `actions.backup.before[0].run_as must be a local user name or quoted "UID:GID" string`
	if err == nil || err.Error() != want {
		t.Fatalf("got %v", err)
	}
}

func TestValidateIdentityIntLimit(t *testing.T) {
	// CPython raises its own ValueError once a numeric part has more than
	// 4300 digits, before the range comparison.
	_, err := ValidateIdentity(strings.Repeat("1", 4301)+":1", "user")
	want := "Exceeds the limit (4300 digits) for integer string conversion: " +
		"value has 4301 digits; use sys.set_int_max_str_digits() to increase the limit"
	if err == nil || err.Error() != want || !errs.Is(err, errs.ValueError) {
		t.Fatalf("got %v", err)
	}
}

// Ports BeforeActionTests.test_numeric_uid_gid_does_not_require_passwd_entry.
func TestNumericUIDGIDDoesNotRequirePasswdEntry(t *testing.T) {
	record, err := AccountFor("12345:23456")
	if err != nil {
		t.Fatal(err)
	}
	if record.UID != 12345 || record.GID != 23456 {
		t.Fatalf("record = %+v", record)
	}
	if record.Name != "12345:23456" || record.Home != "/" {
		t.Fatalf("record = %+v", record)
	}
	env, err := FixedEnvironment("12345:23456")
	if err != nil || env[0] != "HOME=/" {
		t.Fatalf("env = %v, %v", env, err)
	}
	t.Cleanup(func() { geteuid = os.Geteuid; getegid = os.Getegid })
	geteuid = func() int { return 0 }
	getegid = func() int { return 0 }
	cred, err := SubprocessIdentity("12345:23456")
	if err != nil {
		t.Fatal(err)
	}
	want := &syscall.Credential{Uid: 12345, Gid: 23456, Groups: []uint32{}}
	if !reflect.DeepEqual(cred, want) {
		t.Fatalf("cred = %+v", cred)
	}
	if cred.Groups == nil || len(cred.Groups) != 0 || cred.NoSetGroups {
		t.Fatalf("supplementary groups must be cleared with setgroups(0): %+v", cred)
	}
}

func TestAccountNumericRejectsInvalidValue(t *testing.T) {
	for _, value := range []any{"4294967295:1", "nobody name", nil} {
		_, err := AccountFor(value)
		if err == nil || err.Error() != invalidMessage {
			t.Errorf("AccountFor(%#v) error = %v", value, err)
		}
	}
}

func fakeLookup(t *testing.T, users map[string]*user.User) {
	t.Helper()
	old := lookupUser
	t.Cleanup(func() { lookupUser = old })
	lookupUser = func(name string) (*user.User, error) {
		if record, ok := users[name]; ok {
			return record, nil
		}
		return nil, user.UnknownUserError(name)
	}
}

func TestAccountNameLookup(t *testing.T) {
	fakeLookup(t, map[string]*user.User{
		"svc": {Username: "svc", Uid: "990", Gid: "991", HomeDir: "/var/lib/svc"},
	})
	record, err := AccountFor("svc")
	if err != nil {
		t.Fatal(err)
	}
	if want := (Account{Name: "svc", UID: 990, GID: 991, Home: "/var/lib/svc"}); record != want {
		t.Fatalf("record = %+v", record)
	}
	env, err := FixedEnvironment("svc")
	if err != nil || env[0] != "HOME=/var/lib/svc" {
		t.Fatalf("env = %v, %v", env, err)
	}
}

func TestAccountUnknownUser(t *testing.T) {
	fakeLookup(t, nil)
	_, err := AccountFor("ghost")
	if err == nil || err.Error() != "local user does not exist: ghost" || !errs.Is(err, errs.ValueError) {
		t.Fatalf("err = %v", err)
	}
	for _, fn := range []func() error{
		func() error { _, err := SubprocessIdentity("ghost"); return err },
		func() error { _, err := FixedEnvironment("ghost"); return err },
	} {
		if err := fn(); err == nil || err.Error() != "local user does not exist: ghost" {
			t.Errorf("err = %v", err)
		}
	}
}

// The real /etc/passwd: the user running the tests (Python tests use
// pwd.getpwuid(os.geteuid())).
func TestAccountCurrentUserFromPasswd(t *testing.T) {
	current, err := user.LookupId(strconv.Itoa(os.Geteuid()))
	if err != nil {
		t.Skipf("current uid has no passwd entry: %v", err)
	}
	record, err := AccountFor(current.Username)
	if err != nil {
		t.Fatal(err)
	}
	if strconv.Itoa(int(record.UID)) != current.Uid || record.Home != current.HomeDir || record.Name != current.Username {
		t.Fatalf("record = %+v, current = %+v", record, current)
	}
}

func TestAccountRoot(t *testing.T) {
	record, err := AccountFor("root")
	if err != nil {
		t.Skipf("no root entry: %v", err)
	}
	if record.UID != 0 || record.GID != 0 || record.Name != "root" {
		t.Fatalf("record = %+v", record)
	}
}

func TestSubprocessIdentity(t *testing.T) {
	t.Cleanup(func() { geteuid = os.Geteuid; getegid = os.Getegid })
	set := func(euid, egid int) {
		geteuid = func() int { return euid }
		getegid = func() int { return egid }
	}

	// Same uid and gid: Python returns {}.
	set(1000, 1000)
	cred, err := SubprocessIdentity("1000:1000")
	if err != nil || cred != nil {
		t.Fatalf("same identity: %+v, %v", cred, err)
	}
	set(0, 0)
	if cred, err := SubprocessIdentity("0:0"); err != nil || cred != nil {
		t.Fatalf("root as root: %+v, %v", cred, err)
	}

	// Different gid only: still a change.
	set(0, 5)
	cred, err = SubprocessIdentity("0:0")
	if err != nil || cred == nil || cred.Uid != 0 || cred.Gid != 0 || len(cred.Groups) != 0 || cred.NoSetGroups {
		t.Fatalf("gid change: %+v, %v", cred, err)
	}

	// Not root and a different identity.
	set(1000, 1000)
	_, err = SubprocessIdentity("1000:1001")
	want := "cannot run as 1000:1001 without root coordinator privileges"
	if err == nil || err.Error() != want || !errs.Is(err, errs.PermissionError) {
		t.Fatalf("err = %v", err)
	}
	_, err = SubprocessIdentity("1001:1000")
	if err == nil || err.Error() != "cannot run as 1001:1000 without root coordinator privileges" {
		t.Fatalf("err = %v", err)
	}
}

func TestSubprocessIdentityNamedUserAsRoot(t *testing.T) {
	fakeLookup(t, map[string]*user.User{
		"svc": {Username: "svc", Uid: "990", Gid: "991", HomeDir: "/var/lib/svc"},
	})
	t.Cleanup(func() { geteuid = os.Geteuid; getegid = os.Getegid })
	geteuid = func() int { return 0 }
	getegid = func() int { return 0 }
	cred, err := SubprocessIdentity("svc")
	if err != nil {
		t.Fatal(err)
	}
	if want := (&syscall.Credential{Uid: 990, Gid: 991, Groups: []uint32{}}); !reflect.DeepEqual(cred, want) {
		t.Fatalf("cred = %+v", cred)
	}
}

func TestFixedEnvironmentContentsAndOrder(t *testing.T) {
	env, err := FixedEnvironment("1:2")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"HOME=/",
		"LANG=C.UTF-8",
		"LC_ALL=C.UTF-8",
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
	}
	if !reflect.DeepEqual(env, want) {
		t.Fatalf("env = %q", env)
	}
	if "PATH="+FixedPATH != want[3] {
		t.Fatal("FixedPATH differs")
	}
}

func TestActionUser(t *testing.T) {
	value, err := ActionUser(map[string]any{"name": "x", "run_as": "root"})
	if err != nil || value != "root" {
		t.Fatalf("got %v, %v", value, err)
	}
	// Python: action['run_as'] raises KeyError('run_as').
	_, err = ActionUser(map[string]any{"name": "x"})
	if err == nil || err.Error() != "'run_as'" || !errs.Is(err, errs.KeyError) {
		t.Fatalf("err = %v", err)
	}
	// A present but non-string value is returned as is; AccountFor rejects it.
	value, err = ActionUser(map[string]any{"run_as": nil})
	if err != nil || value != nil {
		t.Fatalf("got %v, %v", value, err)
	}
}

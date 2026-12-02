package identity

import (
	"errors"
	"os"
	"os/user"
	"strconv"
	"strings"
	"syscall"

	"github.com/flier268/homelab-backup/internal/errs"
)

// MaxID is the largest valid uid or gid (2**32 - 2): 2**32-1 is the "no
// change" value of setresuid and friends.
const MaxID = 1<<32 - 2

// FixedPATH is the PATH of the fixed action environment.
const FixedPATH = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// Test seams for the process ids and the user database lookup.
var (
	geteuid    = os.Geteuid
	getegid    = os.Getegid
	lookupUser = user.Lookup
)

// Account is a resolved user: name, ids and home directory.
type Account struct {
	Name string
	UID  uint32
	GID  uint32
	Home string
}

func invalidIdentity(field string) error {
	return errs.Invalidf("%s must be a local user name or quoted \"UID:GID\" string", field)
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// splitNumeric splits a "UID:GID" value (the whole of [0-9]+:[0-9]+).
func splitNumeric(value string) (uid, gid string, ok bool) {
	uid, gid, found := strings.Cut(value, ":")
	if !found || !isDigits(uid) || !isDigits(gid) {
		return "", "", false
	}
	return uid, gid, true
}

// userName reports whether value is a user name: the whole of
// [a-z_][a-z0-9_-]{0,31}.
func userName(value string) bool {
	if len(value) == 0 || len(value) > 32 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		lower := c >= 'a' && c <= 'z'
		if i == 0 {
			if !lower && c != '_' {
				return false
			}
			continue
		}
		if !lower && c != '_' && c != '-' && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// numericIdentity parses [0-9]+:[0-9]+. numeric is false for any other
// shape; inRange is false when either id exceeds MaxID.
func numericIdentity(value string) (uid, gid uint32, numeric, inRange bool) {
	uidText, gidText, numeric := splitNumeric(value)
	if !numeric {
		return 0, 0, false, false
	}
	parse := func(digits string) (uint32, bool) {
		n, err := strconv.ParseUint(strings.TrimLeft(digits, "0")+"0", 10, 64)
		if err != nil || n/10 > MaxID {
			return 0, false
		}
		return uint32(n / 10), true
	}
	uid, uidOK := parse(uidText)
	gid, gidOK := parse(gidText)
	return uid, gid, true, uidOK && gidOK
}

// ValidateIdentity returns value when it is a
// string holding a user name or an in-range "UID:GID". field names the
// manifest field in the error (AccountFor uses "user").
func ValidateIdentity(value any, field string) (string, error) {
	text, isString := value.(string)
	if !isString {
		return "", invalidIdentity(field)
	}
	_, _, numeric, inRange := numericIdentity(text)
	if numeric {
		if inRange {
			return text, nil
		}
	} else if userName(text) {
		return text, nil
	}
	return "", invalidIdentity(field)
}

// AccountFor resolves a user name or "UID:GID". A numeric "UID:GID" has no user
// database entry: its Name is the value itself and Home is "/". Names are
// looked up in /etc/passwd only (see the package comment).
func AccountFor(value any) (Account, error) {
	text, err := ValidateIdentity(value, "user")
	if err != nil {
		return Account{}, err
	}
	uid, gid, numeric, _ := numericIdentity(text)
	if numeric {
		return Account{Name: text, UID: uid, GID: gid, Home: "/"}, nil
	}
	record, err := lookupUser(text)
	if err != nil {
		var unknown user.UnknownUserError
		if errors.As(err, &unknown) {
			return Account{}, errs.Invalidf("local user does not exist: %s", text)
		}
		return Account{}, err
	}
	uidNum, uidErr := strconv.ParseUint(record.Uid, 10, 32)
	gidNum, gidErr := strconv.ParseUint(record.Gid, 10, 32)
	if uidErr != nil || gidErr != nil {
		return Account{}, errs.Invalidf("local user does not exist: %s", text)
	}
	return Account{Name: record.Username, UID: uint32(uidNum), GID: uint32(gidNum), Home: record.HomeDir}, nil
}

// SubprocessIdentity returns the credential that makes a child run as the
// given user, discarding root and supplementary groups. The result is nil
// when the process already has that uid and gid. Otherwise the credential
// has an empty Groups list with NoSetGroups false, so Go calls
// setgroups(0, nil). Assign it to exec.Cmd.SysProcAttr.Credential.
func SubprocessIdentity(value any) (*syscall.Credential, error) {
	record, err := AccountFor(value)
	if err != nil {
		return nil, err
	}
	if uint32(geteuid()) == record.UID && uint32(getegid()) == record.GID {
		return nil, nil
	}
	if geteuid() != 0 {
		return nil, errs.Errorf(errs.Permission,
			"cannot run as %d:%d without root coordinator privileges", record.UID, record.GID)
	}
	return &syscall.Credential{Uid: record.UID, Gid: record.GID, Groups: []uint32{}}, nil
}

// FixedEnvironment returns the fixed environment of an action run as the
// given user. The entries are "KEY=value" in the order HOME, LANG, LC_ALL,
// PATH. Callers that add keys (BACKUPCTL_*) append them after these.
func FixedEnvironment(value any) ([]string, error) {
	record, err := AccountFor(value)
	if err != nil {
		return nil, err
	}
	return []string{
		"HOME=" + record.Home,
		"LANG=C.UTF-8",
		"LC_ALL=C.UTF-8",
		"PATH=" + FixedPATH,
	}, nil
}

// ActionUser returns action["run_as"]. The raw value is returned
// unvalidated; AccountFor validates it. A missing key is a MissingKey.
func ActionUser(action map[string]any) (any, error) {
	value, ok := action["run_as"]
	if !ok {
		return nil, errs.Errorf(errs.MissingKey, "action has no run_as")
	}
	return value, nil
}

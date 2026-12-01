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

// MaxID ports MAX_ID (2**32 - 2): 2**32-1 is the "no change" value of
// setresuid and friends.
const MaxID = 1<<32 - 2

// FixedPATH is the PATH of fixed_environment.
const FixedPATH = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// pyIntMaxStrDigits is CPython's default int-from-string digit limit.
const pyIntMaxStrDigits = 4300

// Test seams, one per Python mock.patch target.
var (
	geteuid    = os.Geteuid
	getegid    = os.Getegid
	lookupUser = user.Lookup
)

// Account ports identity.Account.
type Account struct {
	Name string
	UID  uint32
	GID  uint32
	Home string
}

func invalidIdentity(field string) error {
	return errs.Value("%s must be a local user name or quoted \"UID:GID\" string", field)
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

// splitNumeric ports NUMERIC_IDENTITY_RE.fullmatch: [0-9]+:[0-9]+.
func splitNumeric(value string) (uid, gid string, ok bool) {
	uid, gid, found := strings.Cut(value, ":")
	if !found || !isDigits(uid) || !isDigits(gid) {
		return "", "", false
	}
	return uid, gid, true
}

// userName ports USER_RE.fullmatch: [a-z_][a-z0-9_-]{0,31}.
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

// parseID ports int(item) followed by the "<= MAX_ID" test. inRange is false
// for values above MAX_ID. Like CPython, converting more than 4300 digits
// raises ValueError instead.
func parseID(digits string) (id uint32, inRange bool, err error) {
	if len(digits) > pyIntMaxStrDigits {
		return 0, false, errs.Value(
			"Exceeds the limit (%d digits) for integer string conversion: "+
				"value has %d digits; use sys.set_int_max_str_digits() to increase the limit",
			pyIntMaxStrDigits, len(digits))
	}
	trimmed := strings.TrimLeft(digits, "0")
	if len(trimmed) > 10 {
		return 0, false, nil
	}
	if trimmed == "" {
		return 0, true, nil
	}
	n, perr := strconv.ParseUint(trimmed, 10, 64)
	if perr != nil || n > MaxID {
		return 0, false, nil
	}
	return uint32(n), true, nil
}

// numericIdentity returns numeric=false when value is not of the UID:GID
// shape. A numeric value above MAX_ID is reported as inRange=false.
func numericIdentity(value string) (uid, gid uint32, numeric, inRange bool, err error) {
	uidText, gidText, numeric := splitNumeric(value)
	if !numeric {
		return 0, 0, false, false, nil
	}
	uid, uidOK, err := parseID(uidText)
	if err != nil {
		return 0, 0, true, false, err
	}
	gid, gidOK, err := parseID(gidText)
	if err != nil {
		return 0, 0, true, false, err
	}
	return uid, gid, true, uidOK && gidOK, nil
}

// ValidateIdentity ports validate_identity. It returns value when it is a
// string holding a user name or an in-range "UID:GID". field names the
// manifest field in the error (Python's default is "user").
func ValidateIdentity(value any, field string) (string, error) {
	text, isString := value.(string)
	if !isString {
		return "", invalidIdentity(field)
	}
	_, _, numeric, inRange, err := numericIdentity(text)
	if err != nil {
		return "", err
	}
	if numeric {
		if inRange {
			return text, nil
		}
	} else if userName(text) {
		return text, nil
	}
	return "", invalidIdentity(field)
}

// AccountFor ports identity.account. A numeric "UID:GID" has no user
// database entry: its Name is the value itself and Home is "/". Names are
// looked up in /etc/passwd only (see the package comment).
func AccountFor(value any) (Account, error) {
	text, err := ValidateIdentity(value, "user")
	if err != nil {
		return Account{}, err
	}
	uid, gid, numeric, _, err := numericIdentity(text)
	if err != nil {
		return Account{}, err
	}
	if numeric {
		return Account{Name: text, UID: uid, GID: gid, Home: "/"}, nil
	}
	record, err := lookupUser(text)
	if err != nil {
		var unknown user.UnknownUserError
		if errors.As(err, &unknown) {
			return Account{}, errs.Value("local user does not exist: %s", text)
		}
		return Account{}, err
	}
	uidNum, uidErr := strconv.ParseUint(record.Uid, 10, 32)
	gidNum, gidErr := strconv.ParseUint(record.Gid, 10, 32)
	if uidErr != nil || gidErr != nil {
		return Account{}, errs.Value("local user does not exist: %s", text)
	}
	return Account{Name: record.Username, UID: uint32(uidNum), GID: uint32(gidNum), Home: record.HomeDir}, nil
}

// SubprocessIdentity ports subprocess_identity, which returns Popen kwargs
// that discard root and supplementary groups. The result is nil where Python
// returns {} (the process already has that uid and gid). Otherwise the
// credential has an empty Groups list with NoSetGroups false, so Go calls
// setgroups(0, nil) like Python's extra_groups=[]. Assign it to
// exec.Cmd.SysProcAttr.Credential.
func SubprocessIdentity(value any) (*syscall.Credential, error) {
	record, err := AccountFor(value)
	if err != nil {
		return nil, err
	}
	if uint32(geteuid()) == record.UID && uint32(getegid()) == record.GID {
		return nil, nil
	}
	if geteuid() != 0 {
		return nil, errs.Errorf(errs.PermissionError,
			"cannot run as %d:%d without root coordinator privileges", record.UID, record.GID)
	}
	return &syscall.Credential{Uid: record.UID, Gid: record.GID, Groups: []uint32{}}, nil
}

// FixedEnvironment ports fixed_environment. The entries are "KEY=value" in
// the Python dict order: HOME, LANG, LC_ALL, PATH. Callers that add keys
// (BACKUPCTL_*) append them after these, as dict.update does.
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

// ActionUser ports action_user: action['run_as']. The raw value is returned
// unvalidated, as in Python; AccountFor validates it.
func ActionUser(action map[string]any) (any, error) {
	value, ok := action["run_as"]
	if !ok {
		return nil, errs.New(errs.KeyError, "'run_as'")
	}
	return value, nil
}

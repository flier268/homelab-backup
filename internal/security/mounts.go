package security

import (
	"os"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/flier268/homelab-backup/internal/errs"
)

// MountInfoPath is MOUNTINFO_PATH.
const MountInfoPath = "/proc/self/mountinfo"

// MountRecord ports security.MountRecord. FilesystemRoot and MountPoint
// hold str(Path(...)) of the decoded mountinfo fields.
type MountRecord struct {
	MountID        int
	ParentID       int
	Device         string
	FilesystemRoot string
	MountPoint     string
	FilesystemType string
	Source         string
}

var mountinfoEscapes = []struct{ escaped, decoded string }{
	{`\040`, " "}, {`\011`, "\t"}, {`\012`, "\n"}, {`\134`, `\`},
}

// decodeMountinfo is _decode_mountinfo: sequential replacement, so
// "\134040" decodes to "\040", as in Python.
func decodeMountinfo(value string) string {
	for _, e := range mountinfoEscapes {
		value = strings.ReplaceAll(value, e.escaped, e.decoded)
	}
	return value
}

// MountRecords ports security.mount_records. path "" is Python's None
// (MOUNTINFO_PATH).
func MountRecords(path string) ([]MountRecord, error) {
	if path == "" {
		path = mountInfoPath
	}
	data, err := os.ReadFile(parsePath(path).String())
	if err != nil {
		return nil, errs.Errorf(errs.RuntimeError, "cannot inspect mounted filesystems: %w", errs.FromOS(err))
	}
	// Path.read_text(encoding='utf-8'): strict decoding (a ValueError that
	// mount_records does not catch) and universal newlines.
	text, err := errs.DecodeUTF8(data)
	if err != nil {
		return nil, err
	}
	records := []MountRecord{}
	for _, line := range pySplitLines(universalNewlines(text)) {
		record, ok := parseMountLine(line)
		if !ok {
			return nil, errs.Runtime("cannot parse mounted filesystems: malformed %s", path)
		}
		records = append(records, record)
	}
	return records, nil
}

func parseMountLine(line string) (MountRecord, bool) {
	fields := pySplit(line)
	separator := slices.Index(fields, "-")
	if separator < 0 || len(fields) < 5 || separator+2 >= len(fields) {
		return MountRecord{}, false
	}
	mountID, ok := pyInt(fields[0])
	if !ok {
		return MountRecord{}, false
	}
	parentID, ok := pyInt(fields[1])
	if !ok {
		return MountRecord{}, false
	}
	return MountRecord{
		MountID:        mountID,
		ParentID:       parentID,
		Device:         fields[2],
		FilesystemRoot: parsePath(decodeMountinfo(fields[3])).String(),
		MountPoint:     parsePath(decodeMountinfo(fields[4])).String(),
		FilesystemType: fields[separator+1],
		Source:         decodeMountinfo(fields[separator+2]),
	}, true
}

// pyInt is int(text) for ASCII digits with an optional sign and single
// underscores between digits. Python also accepts non-ASCII decimal digits
// and unbounded values; mountinfo has neither.
func pyInt(text string) (int, bool) {
	digits := strings.TrimLeft(text, "+-")
	if len(text)-len(digits) > 1 || digits == "" || digits[0] == '_' || digits[len(digits)-1] == '_' || strings.Contains(digits, "__") {
		return 0, false
	}
	value, err := strconv.ParseInt(text[:len(text)-len(digits)]+strings.ReplaceAll(digits, "_", ""), 10, 0)
	if err != nil {
		return 0, false
	}
	return int(value), true
}

// pyIsSpace is str.isspace for one character.
func pyIsSpace(r rune) bool { return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f) }

// pySplit is str.split() without arguments.
func pySplit(s string) []string { return strings.FieldsFunc(s, pyIsSpace) }

// pySplitLines is str.splitlines().
func pySplitLines(s string) []string {
	var lines []string
	runes := []rune(s)
	var b strings.Builder
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch r {
		case '\n', '\v', '\f', '\x1c', '\x1d', '\x1e', '\u0085', ' ', ' ':
			lines = append(lines, b.String())
			b.Reset()
		case '\r':
			lines = append(lines, b.String())
			b.Reset()
			if i+1 < len(runes) && runes[i+1] == '\n' {
				i++
			}
		default:
			b.WriteRune(r)
		}
	}
	if b.Len() > 0 {
		lines = append(lines, b.String())
	}
	return lines
}

// universalNewlines is text-mode reading with newline=None.
func universalNewlines(s string) string {
	if !strings.Contains(s, "\r") {
		return s
	}
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

// ContainingMount ports security.containing_mount: the record with the
// longest mount point containing path, the higher mount id on a tie.
// Like Python's "records or mount_records()", an empty records slice reads
// MOUNTINFO_PATH.
func ContainingMount(path string, records []MountRecord) (MountRecord, error) {
	p, err := lexicalAbsolute(path)
	if err != nil {
		return MountRecord{}, err
	}
	if len(records) == 0 {
		records, err = MountRecords("")
		if err != nil {
			return MountRecord{}, err
		}
	}
	var best MountRecord
	bestParts, found := 0, false
	for _, item := range records {
		mount := parsePath(item.MountPoint)
		if !p.equal(mount) && !mount.isParentOf(p) {
			continue
		}
		parts := len(mount.allParts())
		// max() keeps the first of equal keys.
		if !found || parts > bestParts || (parts == bestParts && item.MountID > best.MountID) {
			best, bestParts, found = item, parts, true
		}
	}
	if !found {
		return MountRecord{}, errs.Runtime("cannot determine filesystem for %s", p)
	}
	return best, nil
}

// ValidateMountBoundary ports security.validate_mount_boundary: refuse a
// mount below root other than root's own mount. An empty records slice
// reads MOUNTINFO_PATH (Python: "records or mount_records()").
func ValidateMountBoundary(root string, records []MountRecord) (MountRecord, error) {
	if len(records) == 0 {
		var err error
		records, err = MountRecords("")
		if err != nil {
			return MountRecord{}, err
		}
	}
	r, err := lexicalAbsolute(root)
	if err != nil {
		return MountRecord{}, err
	}
	anchor, err := ContainingMount(r.String(), records)
	if err != nil {
		return MountRecord{}, err
	}
	anchorPoint := parsePath(anchor.MountPoint)
	var nested []pyPath
	for _, item := range records {
		mount := parsePath(item.MountPoint)
		if mount.equal(anchorPoint) {
			continue
		}
		inside, err := pathContains(r.String(), item.MountPoint)
		if err != nil {
			return MountRecord{}, err
		}
		if inside {
			nested = append(nested, mount)
		}
	}
	if len(nested) > 0 {
		// sorted() of Path objects.
		first := slices.MinFunc(nested, func(a, b pyPath) int {
			if lessPath(a, b) {
				return -1
			}
			if lessPath(b, a) {
				return 1
			}
			return 0
		})
		return MountRecord{}, errs.Value("nested mount is not supported: %s", first)
	}
	return anchor, nil
}

// ValidateDataMountBoundary ports security.validate_data_mount_boundary:
// refuse nested mounts while allowing path itself to be a mount point.
// Unlike ContainingMount, only a nil records slice reads MOUNTINFO_PATH; a
// non-nil empty slice means "no mounts" (Python checks "is None" here).
func ValidateDataMountBoundary(path string, records []MountRecord) error {
	p, err := lexicalAbsolute(path)
	if err != nil {
		return err
	}
	if records == nil {
		records, err = MountRecords("")
		if err != nil {
			return err
		}
	}
	var nested []string
	for _, item := range records {
		if parsePath(item.MountPoint).equal(p) {
			continue
		}
		inside, err := pathContains(p.String(), item.MountPoint)
		if err != nil {
			return err
		}
		if inside {
			nested = append(nested, parsePath(item.MountPoint).String())
		}
	}
	if len(nested) > 0 {
		// sorted() of str values.
		return errs.Value("nested mount is not supported: %s", slices.Min(nested))
	}
	return nil
}

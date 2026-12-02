package security

import (
	"os"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/flier268/homelab-backup/internal/errs"
)

// MountRecord ports security.MountRecord. FilesystemRoot and MountPoint are
// the decoded, pathlib-normalised mountinfo fields.
type MountRecord struct {
	MountID        int
	ParentID       int
	Device         string
	FilesystemRoot string
	MountPoint     string
	FilesystemType string
	Source         string
}

// decodeField is _decode_mountinfo: sequential replacement, so "\134040"
// decodes to "\040", as in Python.
func decodeField(value string) string {
	for _, r := range [][2]string{{`\040`, " "}, {`\011`, "\t"}, {`\012`, "\n"}, {`\134`, `\`}} {
		value = strings.ReplaceAll(value, r[0], r[1])
	}
	return value
}

// mountRecords ports security.mount_records; path "" reads
// /proc/self/mountinfo.
func mountRecords(path string) ([]MountRecord, error) {
	if path == "" {
		path = mountInfoPath
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, errs.Runtime("cannot inspect mounted filesystems: %w", err)
	}
	if !utf8.Valid(data) {
		// Python's read_text(encoding='utf-8') raises a ValueError here.
		return nil, errs.Value("%s is not valid UTF-8", path)
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	records := []MountRecord{}
	if text == "" {
		return records, nil
	}
	for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		record, ok := parseMountLine(line)
		if !ok {
			return nil, errs.Runtime("cannot parse mounted filesystems: malformed %s", path)
		}
		records = append(records, record)
	}
	return records, nil
}

func parseMountLine(line string) (MountRecord, bool) {
	fields := strings.Fields(line)
	separator := slices.Index(fields, "-")
	if separator < 0 || len(fields) < 5 || separator+2 >= len(fields) {
		return MountRecord{}, false
	}
	mountID, err1 := strconv.Atoi(fields[0])
	parentID, err2 := strconv.Atoi(fields[1])
	if err1 != nil || err2 != nil {
		return MountRecord{}, false
	}
	return MountRecord{
		MountID:        mountID,
		ParentID:       parentID,
		Device:         fields[2],
		FilesystemRoot: parsePath(decodeField(fields[3])).String(),
		MountPoint:     parsePath(decodeField(fields[4])).String(),
		FilesystemType: fields[separator+1],
		Source:         decodeField(fields[separator+2]),
	}, true
}

// ContainingMount ports security.containing_mount: the mount with the
// longest mount point containing path (the higher mount id on a tie), read
// from /proc/self/mountinfo.
func ContainingMount(path string) (MountRecord, error) {
	return containingMount(path, nil)
}

// containingMount takes records for tests; nil or empty reads mountinfo,
// as Python's "records or mount_records()".
func containingMount(path string, records []MountRecord) (MountRecord, error) {
	p, err := lexicalAbsolute(path)
	if err != nil {
		return MountRecord{}, err
	}
	if len(records) == 0 {
		if records, err = mountRecords(""); err != nil {
			return MountRecord{}, err
		}
	}
	var best MountRecord
	bestDepth := -1
	for _, item := range records {
		mount := parsePath(item.MountPoint)
		if !mount.contains(p) {
			continue
		}
		if d := mount.depth(); d > bestDepth || (d == bestDepth && item.MountID > best.MountID) {
			best, bestDepth = item, d
		}
	}
	if bestDepth < 0 {
		return MountRecord{}, errs.Runtime("cannot determine filesystem for %s", p)
	}
	return best, nil
}

// nestedMount returns the first (sorted) mount point strictly below root,
// skipping skip, or "".
func nestedMount(root, skip pyPath, records []MountRecord) string {
	var nested []string
	for _, item := range records {
		mount := parsePath(item.MountPoint)
		if !mount.equal(skip) && root.contains(mount) {
			nested = append(nested, mount.String())
		}
	}
	if len(nested) == 0 {
		return ""
	}
	return slices.Min(nested)
}

// validateMountBoundary ports security.validate_mount_boundary: refuse a
// mount below root other than root's own mount. Nil or empty records read
// mountinfo.
func validateMountBoundary(root string, records []MountRecord) (MountRecord, error) {
	if len(records) == 0 {
		var err error
		if records, err = mountRecords(""); err != nil {
			return MountRecord{}, err
		}
	}
	r, err := lexicalAbsolute(root)
	if err != nil {
		return MountRecord{}, err
	}
	anchor, err := containingMount(r.String(), records)
	if err != nil {
		return MountRecord{}, err
	}
	if nested := nestedMount(r, parsePath(anchor.MountPoint), records); nested != "" {
		return MountRecord{}, errs.Value("nested mount is not supported: %s", nested)
	}
	return anchor, nil
}

// ValidateDataMountBoundary ports security.validate_data_mount_boundary:
// refuse mounts nested below path, which may itself be a mount point
// (rsync --one-file-system would silently skip them).
func ValidateDataMountBoundary(path string) error {
	records, err := mountRecords("")
	if err != nil {
		return err
	}
	return validateDataMountBoundary(path, records)
}

// validateDataMountBoundary checks against the given records (Python's
// records= argument; an empty slice means no mounts).
func validateDataMountBoundary(path string, records []MountRecord) error {
	p, err := lexicalAbsolute(path)
	if err != nil {
		return err
	}
	if nested := nestedMount(p, p, records); nested != "" {
		return errs.Value("nested mount is not supported: %s", nested)
	}
	return nil
}

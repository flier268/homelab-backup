package storage

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/manifest"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/types"
)

// readlinkFD is os.readlink(”, dir_fd=fd) on an O_PATH symlink fd.
func readlinkFD(fd int) (string, error) {
	for size := 256; ; size *= 2 {
		buf := make([]byte, size)
		n, err := unix.Readlinkat(fd, "", buf)
		if err != nil {
			return "", &os.PathError{Op: "readlink", Path: fmt.Sprintf("/proc/self/fd/%d", fd), Err: err}
		}
		if n < size {
			return string(buf[:n]), nil
		}
	}
}

// listNames lists an open directory through a descriptor of its own, so
// the caller's descriptor offset is untouched.
func listNames(fd int) ([]string, error) {
	own, err := unix.Openat(fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: ".", Err: err}
	}
	defer unix.Close(own)
	var names []string
	buf := make([]byte, 32*1024)
	for {
		n, err := unix.Getdents(own, buf)
		if err != nil {
			return nil, &os.PathError{Op: "getdents", Path: ".", Err: err}
		}
		if n <= 0 {
			return names, nil
		}
		_, _, names = unix.ParseDirent(buf[:n], -1, names)
	}
}

// estimateOpenSource ports _estimate_open_source: apparent or allocated
// size, whichever is larger, summed over the tree below fd without
// following symlinks. Sockets, FIFOs and devices count their blocks only.
func estimateOpenSource(fd int, st unix.Stat_t, displayPath string) (int64, error) {
	allocated := st.Blocks * 512
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFREG:
		return max(st.Size, allocated), nil
	case unix.S_IFLNK:
		target, err := readlinkFD(fd)
		return max(int64(len(target)), allocated), err
	case unix.S_IFDIR:
	default:
		return 0, errs.Value("unsupported payload object: %s", displayPath)
	}
	total := max(4096, allocated)
	names, err := listNames(fd)
	if err != nil {
		return 0, err
	}
	for _, name := range names {
		var before unix.Stat_t
		if err := unix.Fstatat(fd, name, &before, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return 0, &os.PathError{Op: "stat", Path: filepath.Join(displayPath, name), Err: err}
		}
		var flags int
		switch before.Mode & unix.S_IFMT {
		case unix.S_IFDIR:
			flags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW
		case unix.S_IFREG, unix.S_IFLNK:
			flags = unix.O_PATH | unix.O_NOFOLLOW
		default:
			total += before.Blocks * 512
			continue
		}
		child := filepath.Join(displayPath, name)
		size, err := func() (int64, error) {
			childFD, err := unix.Openat(fd, name, flags|unix.O_CLOEXEC, 0)
			if err != nil {
				return 0, &os.PathError{Op: "open", Path: child, Err: err}
			}
			defer unix.Close(childFD)
			var current unix.Stat_t
			if err := unix.Fstat(childFD, &current); err != nil {
				return 0, &os.PathError{Op: "fstat", Path: child, Err: err}
			}
			if current.Mode&unix.S_IFMT != before.Mode&unix.S_IFMT {
				return 0, errs.Runtime("path source changed during size estimation: %s", child)
			}
			return estimateOpenSource(childFD, current, child)
		}()
		if err != nil {
			return 0, err
		}
		total += size
	}
	return total, nil
}

var (
	createdFiles  = regexp.MustCompile(`(?m)^Number of created files:\s+([0-9][0-9,]*)(?:\s|\(|$)`)
	totalFileSize = regexp.MustCompile(`(?m)^Total file size:\s+([0-9][0-9,]*)\s+bytes$`)
)

// parseFilteredSizeStats ports _parse_filtered_size_stats: the created
// item count and total file size from "rsync --stats".
func parseFilteredSizeStats(output string, source map[string]any) (count, size int64, err error) {
	files, total := createdFiles.FindStringSubmatch(output), totalFileSize.FindStringSubmatch(output)
	invalid := errs.Runtime("invalid filtered size estimate for path source %s", errs.PyRepr(str(source["id"])))
	if files == nil || total == nil {
		return 0, 0, invalid
	}
	count, err1 := strconv.ParseInt(strings.ReplaceAll(files[1], ",", ""), 10, 64)
	size, err2 := strconv.ParseInt(strings.ReplaceAll(total[1], ",", ""), 10, 64)
	if err1 != nil || err2 != nil {
		return 0, 0, invalid
	}
	return count, size, nil
}

// estimateFilteredDirectory ports _estimate_filtered_directory: rsync
// --dry-run --stats with the source's filters into an empty temporary
// directory, under LC_ALL=C so the stats are parseable.
func estimateFilteredDirectory(fd int, source map[string]any, allocationUnit int64) (int64, error) {
	destination, err := os.MkdirTemp("", "homelab-backup-estimate-")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(destination)
	command := []string{"rsync", runner.RsyncArchive, "--numeric-ids", "--dry-run", "--stats", "--one-file-system"}
	command = append(command, BuildPathFilterArgs(source, false)...)
	command = append(command, fmt.Sprintf("/proc/self/fd/%d/", fd), destination+"/")
	env := runner.Environ()
	env["LC_ALL"] = "C"
	result, err := run(command, runner.Options{Capture: true, PassFDs: []int{fd}, Env: env})
	if err != nil {
		return 0, err
	}
	count, size, err := parseFilteredSizeStats(result.Stdout, source)
	return size + count*allocationUnit, err
}

// EstimatePathSource ports estimate_path_source. physicalSource "" is
// None: the logical source is estimated after the path policy check;
// otherwise the given path (a Btrfs snapshot) is estimated as is. A
// missing optional source is 0.
func EstimatePathSource(c types.GlobalConfig, m types.ServiceManifest, source map[string]any, physicalSource string, allocationUnit int64) (int64, error) {
	src := physicalSource
	if src == "" {
		src = manifest.SourcePath(m, source)
		if _, err := ValidatePathSourcePolicy(c, m, source); err != nil {
			return 0, err
		}
	}
	fd, st, err := openDataPath(src)
	if errs.Is(err, errs.FileNotFoundError) {
		if required(source) {
			return 0, errs.Value("missing source %s", src)
		}
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer unix.Close(fd)
	if err := validateTree(fd, src); err != nil {
		return 0, err
	}
	if err := validatePathFilterType(source, st, src); err != nil {
		return 0, err
	}
	var size int64
	if isDir(st) && len(BuildPathFilterArgs(source, false)) > 0 {
		size, err = estimateFilteredDirectory(fd, source, allocationUnit)
	} else {
		size, err = estimateOpenSource(fd, st, src)
	}
	if err != nil {
		return 0, err
	}
	if err := verifyPathSource(src, st); err != nil {
		return 0, err
	}
	// A mount that appeared meanwhile would have been left out.
	if err := validateDataMountBoundary(src); err != nil {
		return 0, err
	}
	return size, nil
}

// parseDuSize ports _parse_du_size.
func parseDuSize(result runner.Result, name string) (int64, error) {
	fields := strings.Fields(result.Stdout)
	if len(fields) > 0 {
		digits := strings.Trim(fields[0], "0123456789") == ""
		if n, err := strconv.ParseInt(fields[0], 10, 64); err == nil && digits {
			return n, nil
		}
	}
	return 0, errs.Runtime("invalid size estimate for Docker volume: %s", name)
}

// EstimateVolumeSource ports estimate_volume_source: the larger of du's
// allocated and apparent size inside the helper image. A missing optional
// volume is 0.
func EstimateVolumeSource(c types.GlobalConfig, source map[string]any, name string) (int64, error) {
	name, err := manifest.ValidateDockerVolumeName(name, "")
	if err != nil {
		return 0, err
	}
	exists, err := DockerVolumeExists(name)
	if err != nil {
		return 0, err
	}
	if !exists {
		if required(source) {
			return 0, errs.Runtime("Docker volume does not exist or is inaccessible: %s", name)
		}
		return 0, nil
	}
	base := []string{"docker", "run", "--rm", "--network", "none",
		"--mount", "type=volume,src=" + name + ",dst=/src,readonly",
		str(c["volume_helper_image"]), "du", "-s", "-B1", "-x"}
	result, err := run(append(base[:len(base):len(base)], "/src"), runner.Options{Capture: true})
	if err != nil {
		return 0, err
	}
	allocated, err := parseDuSize(result, name)
	if err != nil {
		return 0, err
	}
	result, err = run(append(base[:len(base):len(base)], "--apparent-size", "/src"), runner.Options{Capture: true})
	if err != nil {
		return 0, err
	}
	apparent, err := parseDuSize(result, name)
	return max(allocated, apparent), err
}

// EstimateBackupSize ports estimate_backup_size: every path source (its
// override from sourceOverrides when present) and every resolved volume.
// The allocation unit is the f_frsize of stagingPath ("" means
// c["staging_root"]).
func EstimateBackupSize(c types.GlobalConfig, m types.ServiceManifest, resolved []ResolvedVolume, sourceOverrides map[string]string, stagingPath string) (int64, error) {
	if stagingPath == "" {
		stagingPath = str(c["staging_root"])
	}
	unit, err := statfsFrsize(stagingPath)
	if err != nil {
		return 0, err
	}
	var total int64
	for _, source := range sources(m, "paths") {
		size, err := EstimatePathSource(c, m, source, sourceOverrides[str(source["id"])], unit)
		if err != nil {
			return 0, err
		}
		total += size
	}
	for _, r := range resolved {
		size, err := EstimateVolumeSource(c, r.Source, r.Name)
		if err != nil {
			return 0, err
		}
		total += size
	}
	return total, nil
}

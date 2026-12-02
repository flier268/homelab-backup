package storage

import (
	"strings"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/manifest"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/types"
)

// localRepositoryPath ports _local_repository_path: the path of a local
// restic repository ("/..." or "local:/..."), or "".
func localRepositoryPath(repository any) (string, error) {
	s, _ := repository.(string)
	switch {
	case strings.HasPrefix(s, "/"):
		return security.LexicalAbsolute(s)
	case strings.HasPrefix(s, "local:/"):
		return security.LexicalAbsolute(strings.TrimPrefix(s, "local:"))
	}
	return "", nil
}

// ValidatePathSourcePolicy ports validate_path_source_policy: a path source
// must not be "/", overlap a configured root, a credential, the lock file
// or a local repository, or overlap the manifest or Compose control files.
// It returns the lexically absolute source path.
func ValidatePathSourcePolicy(c types.GlobalConfig, m types.ServiceManifest, source map[string]any) (string, error) {
	path, err := security.LexicalAbsolute(manifest.SourcePath(m, source))
	if err != nil {
		return "", err
	}
	if path == "/" {
		return "", errs.Value("path source must not be the filesystem root: /")
	}
	type forbidden struct{ name, value string }
	var checks []forbidden
	for _, key := range []string{"staging_root", "restore_root", "cache_root", "state_root",
		"password_file", "rclone_config", "lock_file"} {
		if truthy(c[key]) {
			checks = append(checks, forbidden{key, str(c[key])})
		}
	}
	repository, err := localRepositoryPath(c["repository"])
	if err != nil {
		return "", err
	}
	if repository != "" {
		checks = append(checks, forbidden{"repository", repository})
	}
	for _, check := range checks {
		overlap, err := security.PathsOverlap(path, check.value)
		if err != nil {
			return "", err
		}
		if overlap {
			return "", errs.Value("path source %s must not overlap %s: %s", path, check.name, check.value)
		}
	}
	kind, control, err := manifest.PathSourceControlOverlap(m, source)
	if err != nil {
		return "", err
	}
	if kind != "" {
		return "", errs.Value("path source %s must not overlap protected %s: %s", path, kind, control)
	}
	return path, nil
}

func isDir(st unix.Stat_t) bool { return st.Mode&unix.S_IFMT == unix.S_IFDIR }

// validatePathFilterType ports _validate_path_filter_type: include
// filters need a directory source.
func validatePathFilterType(source map[string]any, st unix.Stat_t, path string) error {
	if truthy(source["include"]) && !isDir(st) {
		return errs.Value("include is only supported for directory path sources: %s", path)
	}
	return nil
}

// ValidateRuntimeSources ports validate_runtime_sources: path sources pass
// the policy, exist (unless optional or allowMissingPaths), contain no
// nested mount and fit their filters; volume sources resolve against model
// (nil asks Compose) and exist unless optional.
func ValidateRuntimeSources(c types.GlobalConfig, m types.ServiceManifest, model map[string]any, allowMissingPaths bool) error {
	for _, source := range sources(m, "paths") {
		path, err := ValidatePathSourcePolicy(c, m, source)
		if err != nil {
			return err
		}
		err = func() error {
			fd, st, err := openDataPath(path)
			if err != nil {
				return err
			}
			defer unix.Close(fd)
			if err := validateDataMountBoundary(path); err != nil {
				return err
			}
			return validatePathFilterType(source, st, path)
		}()
		if errs.Is(err, errs.FileNotFoundError) {
			if required(source) && !allowMissingPaths {
				return errs.Value("missing required source: %s", path)
			}
		} else if err != nil {
			return err
		}
	}
	resolved, err := ResolvedVolumeSources(m, model)
	if err != nil {
		return err
	}
	for _, r := range resolved {
		exists, err := DockerVolumeExists(r.Name)
		if err != nil {
			return err
		}
		if !exists && required(r.Source) {
			return errs.Runtime("Docker volume does not exist or is inaccessible: %s", r.Name)
		}
	}
	return nil
}

// BuildPathFilterArgs ports build_path_filter_args: excludes first, then
// the include list closed by "--exclude * --prune-empty-dirs". With
// protectDestinationDirs, "--filter 'P */'" keeps destination directories
// from --delete.
func BuildPathFilterArgs(source map[string]any, protectDestinationDirs bool) []string {
	var args []string
	for _, item := range stringList(source, "exclude") {
		args = append(args, "--exclude", item)
	}
	if includes := stringList(source, "include"); len(includes) > 0 {
		if protectDestinationDirs {
			args = append(args, "--filter", "P */")
		}
		args = append(args, "--include", "*/")
		for _, item := range includes {
			args = append(args, "--include", item)
		}
		args = append(args, "--exclude", "*", "--prune-empty-dirs")
	}
	return args
}

// ValidatePathPayloads ports validate_path_payloads: every present path
// source passes security.ValidateSourceTree; a missing required source is
// refused unless allowMissing.
func ValidatePathPayloads(c types.GlobalConfig, m types.ServiceManifest, allowMissing bool) error {
	for _, source := range sources(m, "paths") {
		src, err := ValidatePathSourcePolicy(c, m, source)
		if err != nil {
			return err
		}
		fd, _, err := openDataPath(src)
		if errs.Is(err, errs.FileNotFoundError) {
			if required(source) && !allowMissing {
				return errs.Value("missing required source: %s", src)
			}
			continue
		}
		if err != nil {
			return err
		}
		err = validateTree(fd, src)
		unix.Close(fd)
		if err != nil {
			return err
		}
	}
	return nil
}

// validateTree is validate_source_tree with the filesystem type of the
// mount containing path.
func validateTree(fd int, path string) error {
	mount, err := containingMount(path)
	if err != nil {
		return err
	}
	return security.ValidateSourceTree(fd, path, mount.FilesystemType)
}

func sameObject(left, right unix.Stat_t) bool {
	return left.Dev == right.Dev && left.Ino == right.Ino && left.Mode&unix.S_IFMT == right.Mode&unix.S_IFMT
}

// verifyPathSource ports _verify_path_source: src must still be the
// object described by st.
func verifyPathSource(src string, st unix.Stat_t) error {
	fd, current, err := openDataPath(src)
	if errs.Is(err, errs.FileNotFoundError) {
		return errs.Errorf(errs.RuntimeError, "path source changed during backup: %s: %w", src, err)
	}
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	if !sameObject(st, current) {
		return errs.Runtime("path source changed during backup: %s", src)
	}
	return nil
}

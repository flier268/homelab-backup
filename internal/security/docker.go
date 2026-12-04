package security

import (
	"slices"
	"strings"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
)

// DockerMountUsersOptions tune DockerMountUsers; the zero value lists
// running containers and counts writable mounts only.
type DockerMountUsersOptions struct {
	// IncludeStopped lists all containers (docker ps -aq).
	IncludeStopped bool
	// IncludeReadOnly counts read-only mounts too.
	IncludeReadOnly bool
	// Run replaces the package runner. It is called with Options{Quiet,
	// Capture, NoCheck}; a caller's wrapper may override them (storage
	// echoes the command).
	Run runner.Func
}

type dockerContainer struct {
	ID     string `json:"Id"`
	Name   string `json:"Name"`
	Mounts []struct {
		Type   string `json:"Type"`
		Name   string `json:"Name"`
		Source string `json:"Source"`
		RW     *bool  `json:"RW"`
	} `json:"Mounts"`
}

// DockerMountUsers returns the Id (or Name) of every container with a bind
// mount overlapping one of targetPaths or a volume mount of one of
// volumeNames.
func DockerMountUsers(targetPaths, volumeNames []string, opts DockerMountUsersOptions) ([]string, error) {
	if len(targetPaths) == 0 && len(volumeNames) == 0 {
		return nil, nil
	}
	runFn := opts.Run
	if runFn == nil {
		runFn = run
	}
	quiet := runner.Options{Quiet: true, Capture: true, NoCheck: true}
	command := []string{runner.DockerCommand(), "ps", "-q"}
	if opts.IncludeStopped {
		command = []string{runner.DockerCommand(), "ps", "-aq"}
	}
	listed, err := runFn(command, quiet)
	if err != nil {
		return nil, err
	}
	if listed.ReturnCode != 0 {
		return nil, errs.Failedf("cannot enumerate Docker containers")
	}
	ids := strings.Fields(listed.Stdout)
	if len(ids) == 0 {
		return nil, nil
	}
	inspected, err := runFn(append([]string{runner.DockerCommand(), "inspect"}, ids...), quiet)
	if err != nil {
		return nil, err
	}
	if inspected.ReturnCode != 0 {
		return nil, errs.Failedf("cannot inspect Docker containers")
	}
	targets := make([]posixPath, len(targetPaths))
	for i, path := range targetPaths {
		if targets[i], err = lexicalAbsolute(path); err != nil {
			return nil, err
		}
	}
	var containers []dockerContainer
	if err := ReadJSON([]byte(inspected.Stdout), &containers); err != nil {
		return nil, err
	}
	var users []string
	for _, container := range containers {
		user := container.ID
		if user == "" {
			user = container.Name
		}
		for _, mount := range container.Mounts {
			if !opts.IncludeReadOnly && mount.RW != nil && !*mount.RW {
				continue
			}
			if mount.Type == "volume" && slices.Contains(volumeNames, mount.Name) {
				users = append(users, user)
				break
			}
			if mount.Type == "bind" && mount.Source != "" {
				source, err := lexicalAbsolute(mount.Source)
				if err != nil {
					return nil, err
				}
				if overlapsAny(source, targets) {
					users = append(users, user)
					break
				}
			}
		}
	}
	return users, nil
}

func overlapsAny(source posixPath, targets []posixPath) bool {
	for _, target := range targets {
		if source.contains(target) || target.contains(source) {
			return true
		}
	}
	return false
}

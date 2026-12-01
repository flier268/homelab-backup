package security

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
)

// DockerMountUsersOptions are docker_mount_users' keyword arguments. The
// zero value is Python's default (include_stopped=False,
// writable_only=True, run=subprocess.run).
type DockerMountUsersOptions struct {
	// IncludeStopped lists all containers (docker ps -aq).
	IncludeStopped bool
	// IncludeReadOnly is writable_only=False: read-only mounts count too.
	IncludeReadOnly bool
	// Run is run=; nil uses the package runner. It is called with
	// Options{Quiet, Capture, NoCheck}, Python's
	// subprocess.run(text=True, capture_output=True, check=False); a
	// caller's wrapper may override them (storage echoes the command).
	Run runner.Func
}

// DockerMountUsers ports security.docker_mount_users: the Id (or Name) of
// every container whose bind mounts overlap one of targetPaths or whose
// volume mounts use one of volumeNames.
func DockerMountUsers(targetPaths, volumeNames []string, opts DockerMountUsersOptions) ([]string, error) {
	if len(targetPaths) == 0 && len(volumeNames) == 0 {
		return nil, nil
	}
	runFn := opts.Run
	if runFn == nil {
		runFn = run
	}
	quiet := runner.Options{Quiet: true, Capture: true, NoCheck: true}
	command := []string{"docker", "ps", "-q"}
	if opts.IncludeStopped {
		command = []string{"docker", "ps", "-aq"}
	}
	listed, err := runFn(command, quiet)
	if err != nil {
		return nil, err
	}
	if listed.ReturnCode != 0 {
		return nil, errs.Runtime("cannot enumerate Docker containers")
	}
	ids := pySplit(listed.Stdout)
	if len(ids) == 0 {
		return nil, nil
	}
	inspected, err := runFn(append([]string{"docker", "inspect"}, ids...), quiet)
	if err != nil {
		return nil, err
	}
	if inspected.ReturnCode != 0 {
		return nil, errs.Runtime("cannot inspect Docker containers")
	}
	targets := make([]pyPath, 0, len(targetPaths))
	for _, path := range targetPaths {
		target, err := lexicalAbsolute(path)
		if err != nil {
			return nil, err
		}
		targets = append(targets, target)
	}
	volumes := make(map[string]bool, len(volumeNames))
	for _, name := range volumeNames {
		volumes[name] = true
	}

	decoder := json.NewDecoder(bytes.NewReader([]byte(inspected.Stdout)))
	decoder.UseNumber()
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		return nil, errs.Errorf(errs.JSONDecodeError, "%s", err)
	}
	if decoder.More() {
		return nil, errs.New(errs.JSONDecodeError, "Extra data")
	}
	containers, ok := decoded.([]any)
	if !ok {
		return nil, errs.New(errs.TypeError, "docker inspect output is not a JSON list")
	}
	var users []string
	for _, item := range containers {
		container, ok := item.(map[string]any)
		if !ok {
			return nil, errs.New(errs.TypeError, "docker inspect entry is not a JSON object")
		}
		mounts, _ := container["Mounts"].([]any) // "or []": absent, null or empty
		for _, mountItem := range mounts {
			mount, ok := mountItem.(map[string]any)
			if !ok {
				return nil, errs.New(errs.TypeError, "docker inspect mount is not a JSON object")
			}
			if !opts.IncludeReadOnly && mount["RW"] == false {
				continue
			}
			if mount["Type"] == "volume" {
				if name, ok := mount["Name"].(string); ok && volumes[name] {
					users = append(users, containerID(container))
					break
				}
			}
			if mount["Type"] == "bind" && pyTruthy(mount["Source"]) {
				source, ok := mount["Source"].(string)
				if !ok {
					return nil, errs.New(errs.TypeError, fmt.Sprintf(
						"expected str, bytes or os.PathLike object, not %s", pyTypeName(mount["Source"])))
				}
				sourcePath, err := lexicalAbsolute(source)
				if err != nil {
					return nil, err
				}
				if overlapsAny(sourcePath, targets) {
					users = append(users, containerID(container))
					break
				}
			}
		}
	}
	return users, nil
}

func overlapsAny(source pyPath, targets []pyPath) bool {
	for _, target := range targets {
		if source.equal(target) || source.isParentOf(target) || target.isParentOf(source) {
			return true
		}
	}
	return false
}

// containerID is container.get('Id') or container.get('Name'); a missing
// or non-string value (Python would keep the object) becomes "".
func containerID(container map[string]any) string {
	value := container["Id"]
	if !pyTruthy(value) {
		value = container["Name"]
	}
	id, _ := value.(string)
	return id
}

// pyTruthy is bool(value) for decoded JSON.
func pyTruthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case json.Number:
		f, err := v.Float64()
		return err != nil || f != 0
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	}
	return true
}

func pyTypeName(value any) string {
	switch v := value.(type) {
	case bool:
		return "bool"
	case json.Number:
		if _, err := v.Int64(); err == nil {
			return "int"
		}
		return "float"
	case []any:
		return "list"
	case map[string]any:
		return "dict"
	}
	return fmt.Sprintf("%T", value)
}

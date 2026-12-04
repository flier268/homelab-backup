package runner

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"

	"github.com/flier268/homelab-backup/internal/errs"
)

var dockerCommand = "docker"

// DockerCommand is the executable selected for the current backupctl command.
func DockerCommand() string { return dockerCommand }

// SetDockerCommand selects the executable before the CLI dispatches a command.
// Some engine calls (Compose, actions and security probes) have no global config.
func SetDockerCommand(command string) {
	dockerCommand = command
	if command == "" {
		dockerCommand = "docker"
	}
}

// LocalPodman is the endpoint description for daemonless, rootful Podman.
const LocalPodman = "local Podman"

// ValidateDockerEnvironment returns the local Docker socket or LocalPodman.
func ValidateDockerEnvironment(run Func) (string, error) {
	var overrides []string
	for _, name := range []string{"DOCKER_HOST", "DOCKER_CONTEXT", "CONTAINER_HOST", "CONTAINER_CONNECTION"} {
		if os.Getenv(name) != "" {
			overrides = append(overrides, name)
		}
	}
	if len(overrides) > 0 {
		return "", errs.Failedf("Docker endpoint overrides are not supported: %s", strings.Join(overrides, ", "))
	}
	result, err := run([]string{DockerCommand(), "info", "--format", "{{json .}}"}, Options{Capture: true})
	if err != nil {
		return "", err
	}
	var info struct {
		Host struct {
			Security struct {
				Rootless *bool
			}
		}
		SecurityOptions []string
	}
	if err := json.Unmarshal([]byte(result.Stdout), &info); err != nil {
		return "", errs.Failedf("invalid container engine info JSON: %v", err)
	}
	if rootless := info.Host.Security.Rootless; rootless != nil {
		if *rootless {
			return "", errs.Failedf("rootless Podman is not supported")
		}
		return LocalPodman, nil
	}
	if info.SecurityOptions == nil {
		return "", errs.Failedf("unrecognized container engine info JSON: expected Docker SecurityOptions or Podman host.security.rootless")
	}
	if slices.ContainsFunc(info.SecurityOptions, func(option string) bool {
		return slices.Contains(strings.Split(option, ","), "name=rootless")
	}) {
		return "", errs.Failedf("rootless Docker is not supported")
	}
	result, err = run([]string{DockerCommand(), "context", "inspect", "--format", "{{json .Endpoints.docker.Host}}"}, Options{Capture: true})
	if err != nil {
		return "", err
	}
	var endpoint string
	if err := json.Unmarshal([]byte(result.Stdout), &endpoint); err != nil {
		return "", errs.Failedf("cannot determine Docker daemon endpoint")
	}
	if !strings.HasPrefix(endpoint, "unix://") || strings.HasPrefix(endpoint, "unix:///run/user/") {
		return "", errs.Failedf("only a local rootful Docker Unix socket is supported: %s", endpoint)
	}
	return endpoint, nil
}

// BuildVolumeHelper supplies the Dockerfile on stdin for both engines.
func BuildVolumeHelper(run Func, endpoint, tagFlag, image string, content []byte, quiet bool) error {
	argv := []string{DockerCommand(), "build", tagFlag, image, "-"}
	if endpoint == LocalPodman {
		// Podman expects a directory as the context, even with its Containerfile on stdin.
		dir, err := os.MkdirTemp("", "backupctl-helper-")
		if err != nil {
			return errs.FromOS(err)
		}
		defer os.Remove(dir)
		argv = append(argv[:len(argv)-1], "-f", "-", dir)
	}
	_, err := run(argv, Options{Quiet: quiet, Stdin: bytes.NewReader(content)})
	return err
}

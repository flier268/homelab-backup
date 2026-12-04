package install

import (
	"io"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/runner/runnertest"
)

var engineOverrides = []string{"DOCKER_HOST", "DOCKER_CONTEXT", "CONTAINER_HOST", "CONTAINER_CONNECTION"}

func TestDockerEnvironment(t *testing.T) {
	for _, key := range engineOverrides {
		t.Setenv(key, "")
	}
	for _, tc := range []struct {
		name, command, info, context, want, errorText string
	}{
		{"Docker", "/snap/bin/docker", `{"SecurityOptions":["name=seccomp,profile=builtin"]}`, `"unix:///var/run/docker.sock"`, "unix:///var/run/docker.sock", ""},
		{"rootless Docker", "docker", `{"SecurityOptions":["name=rootless"]}`, "", "", "rootless Docker"},
		{"remote Docker", "docker", `{"SecurityOptions":[]}`, `"tcp://remote:2375"`, "", "local rootful Docker Unix socket"},
		{"rootless Docker socket", "docker", `{"SecurityOptions":[]}`, `"unix:///run/user/1000/docker.sock"`, "", "local rootful Docker Unix socket"},
		{"Podman", "podman", `{"host":{"security":{"rootless":false}}}`, "", runner.LocalPodman, ""},
		{"rootless Podman via docker alias", "docker", `{"host":{"security":{"rootless":true}}}`, "", "", "rootless Podman"},
		{"unknown", "docker", `{"host":{"security":{}}}`, "", "", "unrecognized container engine info"},
		{"invalid JSON", "docker", "not json", "", "", "invalid container engine info JSON"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(func() { runner.SetDockerCommand("docker") })
			runner.SetDockerCommand(tc.command)
			var run runner.Func = runner.Run
			fake := runnertest.Install(t, &run).Push(runner.Result{Stdout: tc.info}, nil)
			wantArgs := [][]string{{tc.command, "info", "--format", "{{json .}}"}}
			if tc.context != "" {
				fake.Push(runner.Result{Stdout: tc.context}, nil)
				wantArgs = append(wantArgs, []string{tc.command, "context", "inspect", "--format", "{{json .Endpoints.docker.Host}}"})
			}
			endpoint, err := runner.ValidateDockerEnvironment(run)
			if endpoint != tc.want || (tc.errorText == "" && err != nil) ||
				(tc.errorText != "" && (err == nil || !strings.Contains(err.Error(), tc.errorText))) {
				t.Fatalf("endpoint %q, error %v", endpoint, err)
			}
			if !reflect.DeepEqual(fake.Argvs(), wantArgs) {
				t.Fatalf("commands %q, want %q", fake.Argvs(), wantArgs)
			}
		})
	}
}

func TestDockerEnvironmentRejectsOverridesBeforeRunningCommands(t *testing.T) {
	for _, key := range engineOverrides {
		t.Setenv(key, "")
	}
	for _, key := range engineOverrides {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, "override")
			var run runner.Func = runner.Run
			fake := runnertest.Install(t, &run)
			if _, err := runner.ValidateDockerEnvironment(run); err == nil || !strings.Contains(err.Error(), key) {
				t.Fatalf("error %v, want %s", err, key)
			}
			if len(fake.Calls) != 0 {
				t.Fatalf("ran %q", fake.Argvs())
			}
		})
	}
}

func TestPodmanVolumeHelperBuildUsesEmptyContextAndStdin(t *testing.T) {
	runner.SetDockerCommand("podman")
	t.Cleanup(func() { runner.SetDockerCommand("docker") })
	var run runner.Func = runner.Run
	fake := runnertest.Install(t, &run)
	var context string
	fake.Handler = func(argv []string, opts runner.Options) (runner.Result, error) {
		want := []string{"podman", "build", "--tag", "helper", "-f", "-"}
		if len(argv) != len(want)+1 || !reflect.DeepEqual(argv[:len(want)], want) || opts.Stdin == nil {
			t.Fatalf("unexpected build: %q", argv)
		}
		context = argv[len(want)]
		entries, err := os.ReadDir(context)
		if err != nil || len(entries) != 0 {
			t.Fatalf("build context %q: entries %v, error %v", context, entries, err)
		}
		body, err := io.ReadAll(opts.Stdin)
		if err != nil || string(body) != "FROM scratch\n" {
			t.Fatalf("build stdin %q, error %v", body, err)
		}
		return runner.Result{}, nil
	}
	if err := runner.BuildVolumeHelper(run, runner.LocalPodman, "--tag", "helper", []byte("FROM scratch\n"), true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(context); !os.IsNotExist(err) {
		t.Fatalf("build context cleanup: %v", err)
	}
}

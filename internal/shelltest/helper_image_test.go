package shelltest

// The volume helper Dockerfile and its installation, ported from
// InstallerHelperImageTests and HelperDockerfilePinTests in
// tests/test_helper_image.py.
//
// The base image is pinned by digest; apk packages by major.minor. Alpine
// removes superseded package revisions from its repositories, so exact
// =version pins would break automatic rebuilds; ~major.minor keeps rebuilds
// working, and the installed versions are recorded.

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

type instruction struct{ name, args string }

// dockerfileInstructions ports dockerfile_instructions: (instruction,
// arguments) with continuation lines joined.
func dockerfileInstructions(text string) []instruction {
	var out []instruction
	emit := func(logical string) {
		joined := strings.Join(strings.Fields(logical), " ")
		name, args, _ := strings.Cut(joined, " ")
		out = append(out, instruction{strings.ToUpper(name), args})
	}
	logical := ""
	for _, line := range strings.Split(text, "\n") {
		stripped := strings.TrimSpace(line)
		if logical == "" && (stripped == "" || strings.HasPrefix(stripped, "#")) {
			continue
		}
		if strings.HasSuffix(stripped, `\`) {
			logical += stripped[:len(stripped)-1] + " "
			continue
		}
		logical += stripped
		emit(logical)
		logical = ""
	}
	if logical != "" {
		emit(logical)
	}
	return out
}

var commandSeparator = regexp.MustCompile(`&&|;`)

// apkAddPackages ports apk_add_packages.
func apkAddPackages(instructions []instruction) []string {
	var packages []string
	for _, in := range instructions {
		if in.name != "RUN" {
			continue
		}
		for _, command := range commandSeparator.Split(in.args, -1) {
			words := strings.Fields(command)
			if len(words) < 2 || words[0] != "apk" || words[1] != "add" {
				continue
			}
			for _, word := range words[2:] {
				if !strings.HasPrefix(word, "-") {
					packages = append(packages, word)
				}
			}
		}
	}
	return packages
}

var fuzzyPin = regexp.MustCompile(`^[a-z0-9][a-z0-9._+-]*~[0-9]+\.[0-9]+$`)

func helperInstructions(t *testing.T) []instruction {
	t.Helper()
	return dockerfileInstructions(readRepo(t, "Dockerfile.volume-rsync"))
}

// Ports BindProbeRemovedTests.test_bind_probe_no_longer_exists_anywhere,
// which searched the Python package: no product source mentions the
// removed Docker bind probe.
func TestBindProbeNoLongerExistsAnywhere(t *testing.T) {
	for _, dir := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(repoRoot, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			lower := strings.ToLower(string(data))
			if strings.Contains(lower, "bind_probe") || strings.Contains(lower, "bindprobe") {
				t.Errorf("%s mentions the bind probe", path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestInstallerBundlesHelperDockerfileInRelease(t *testing.T) {
	assertContains(t, readRepo(t, "install.sh"),
		`install -m 0644 Dockerfile.volume-rsync "$RELEASE_NEXT/Dockerfile.volume-rsync"`)
}

func TestBaseImageIsPinnedByTagAndDigest(t *testing.T) {
	base := regexp.MustCompile(`^[a-z0-9][a-z0-9._/-]*:[A-Za-z0-9._-]+@sha256:[0-9a-f]{64}(\s+AS\s+\S+)?$`)
	var bases []string
	for _, in := range helperInstructions(t) {
		if in.name == "FROM" {
			bases = append(bases, in.args)
		}
	}
	if len(bases) == 0 {
		t.Fatal("no FROM")
	}
	for _, b := range bases {
		if !base.MatchString(b) {
			t.Errorf("FROM %s is not pinned by tag and digest", b)
		}
	}
}

func TestEveryApkPackageHasAMajorMinorFuzzyPin(t *testing.T) {
	packages := apkAddPackages(helperInstructions(t))
	var names []string
	for _, p := range packages {
		names = append(names, splitBefore(p, "~"))
	}
	if got := sorted(names); !reflect.DeepEqual(got, []string{"acl", "attr", "coreutils", "rsync"}) {
		t.Errorf("packages = %v", got)
	}
	for _, p := range packages {
		if !fuzzyPin.MatchString(p) {
			t.Errorf("%s has no ~major.minor pin", p)
		}
	}
}

func TestInstalledVersionsAreRecordedInTheSameRun(t *testing.T) {
	var runs []string
	for _, in := range helperInstructions(t) {
		if in.name == "RUN" && strings.Contains(in.args, "apk add") {
			runs = append(runs, in.args)
		}
	}
	if len(runs) != 1 {
		t.Fatalf("%d RUN instructions with apk add, want 1", len(runs))
	}
	var commands []string
	for _, c := range strings.Split(runs[0], "&&") {
		commands = append(commands, strings.TrimSpace(c))
	}
	const record = "/usr/share/volume-rsync-apk-versions.txt"
	has := func(want string) {
		for _, c := range commands {
			if c == want {
				return
			}
		}
		t.Errorf("RUN lacks the command %q", want)
	}
	has("apk info -v | sort > " + record)
	has("cat " + record)
}

func TestPinCheckRejectsExactAndMissingPins(t *testing.T) {
	text := "FROM alpine:3.22\nRUN apk add --no-cache \\\n    rsync \\\n    acl=1-r0 \\\n    attr~2.5\n"
	var pinned []string
	for _, p := range apkAddPackages(dockerfileInstructions(text)) {
		if fuzzyPin.MatchString(p) {
			pinned = append(pinned, p)
		}
	}
	if !reflect.DeepEqual(pinned, []string{"attr~2.5"}) {
		t.Errorf("pinned = %v", pinned)
	}
}

func TestParserFlagsUnpinnedInput(t *testing.T) {
	text := "FROM alpine:3.22\nRUN apk add --no-cache \\\n    rsync \\\n    acl=1-r0\n"
	want := []instruction{
		{"FROM", "alpine:3.22"},
		{"RUN", "apk add --no-cache rsync acl=1-r0"},
	}
	if got := dockerfileInstructions(text); !reflect.DeepEqual(got, want) {
		t.Errorf("instructions = %v", got)
	}
}

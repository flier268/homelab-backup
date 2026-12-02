package shelltest

// The documentation app's repository contract, ported from
// tests/test_docs_contract.py. The two cases that validate the editor's
// fixtures and the documented examples with the runtime validators are in
// internal/manifest (TestDocumentedServiceExamplesAreRuntimeValid) and
// internal/config (TestDocumentedGlobalConfigIsAccepted).

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestDocsAppUsesPnpmExclusively(t *testing.T) {
	var pkg struct {
		PackageManager string `json:"packageManager"`
	}
	if err := json.Unmarshal([]byte(readRepo(t, "docs/package.json")), &pkg); err != nil {
		t.Fatal(err)
	}
	workflow := readRepo(t, ".github/workflows/ci-release.yml")

	if !regexp.MustCompile(`^pnpm@\d+\.\d+\.\d+$`).MatchString(pkg.PackageManager) {
		t.Errorf("packageManager = %q", pkg.PackageManager)
	}
	// CI installs the pnpm version packageManager declares.
	assertContains(t, workflow, "package_json_file: docs/package.json")
	if info, err := os.Stat(filepath.Join(repoRoot, "docs", "pnpm-lock.yaml")); err != nil || !info.Mode().IsRegular() {
		t.Error("docs/pnpm-lock.yaml is missing")
	}
	if exists(filepath.Join(repoRoot, "docs", "package-lock.json")) {
		t.Error("docs/package-lock.json exists")
	}
	assertContains(t, workflow, "cache: pnpm")
	assertContains(t, workflow, "pnpm install --frozen-lockfile")
	assertNotContains(t, workflow, "npm ci")
}

func TestEditorComponentsStayBelowMonolithThreshold(t *testing.T) {
	root := filepath.Join(repoRoot, "docs", "src", "components")
	count := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".vue") {
			return err
		}
		count++
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if lines := strings.Count(string(data), "\n") + 1; lines > 360 {
			rel, _ := filepath.Rel(repoRoot, path)
			t.Errorf("%s has %d lines, more than 360", rel, lines)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if count == 0 {
		t.Fatal("no .vue components found")
	}
}

func TestAppShellDoesNotOwnDomainLogic(t *testing.T) {
	app := readRepo(t, "docs/src/App.vue")
	for _, forbidden := range []string{"parseInventory", "stringify(", "validateDocument", "INVENTORY_COMMAND"} {
		assertNotContains(t, app, forbidden)
	}
}

func TestGuideIsComposedFromVueComponents(t *testing.T) {
	guideView := readRepo(t, "docs/src/components/guide/GuideView.vue")
	for _, forbidden := range []string{"v-html", "?raw", "GUIDE.html"} {
		assertNotContains(t, guideView, forbidden)
	}
	for _, name := range []string{
		"GuideSetupSections.vue",
		"GuideConfigSections.vue",
		"GuideBackupSections.vue",
		"GuideOperationsSections.vue",
	} {
		if !exists(filepath.Join(repoRoot, "docs", "src", "components", "guide", name)) {
			t.Errorf("missing guide component %s", name)
		}
	}
}

func TestGuideIsAGeneratedUntrackedArtifact(t *testing.T) {
	ignored := strings.Split(readRepo(t, ".gitignore"), "\n")
	workflow := readRepo(t, ".github/workflows/ci-release.yml")
	verifier := readRepo(t, "docs/scripts/verify-single-file.mjs")

	found := false
	for _, line := range ignored {
		found = found || line == "GUIDE.html"
	}
	if !found {
		t.Error(".gitignore does not list GUIDE.html")
	}
	assertContains(t, workflow, "docs/dist/GUIDE.html")
	assertContains(t, verifier, "'../../GUIDE.html'")
}

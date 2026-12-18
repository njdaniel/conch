// Package updatemanifestworkflow takes the inline release workflow and local
// desktop artifact fixtures as input, reports test results, and owns the
// regression tests for manifest generation and publication checks.
package updatemanifestworkflow

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/njdaniel/conch/pkg/updateschema"
)

const (
	alphaTag = "v0.1.0-alpha.33"
	workflow = "../../.github/workflows/release.yml"
)

func TestReleaseEvidenceWorkflowContract(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "bash", "../../scripts/release-evidence-workflow-check.sh")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("release workflow contract: %v\n%s", err, out)
	}
}

func TestAttestUpdateManifest(t *testing.T) {
	steps := loadWorkflow(t)
	const (
		linuxCompat     = "desktop-deb/compat.json"
		windowsCompat   = "desktop-windows/compat.json"
		linuxVersions   = "desktop-deb/versions.json"
		windowsVersions = "desktop-windows/versions.json"
	)
	tests := []struct {
		name, changeFile, contents, wantError string
		stable                                bool
	}{
		{name: "prerelease"},
		{name: "stable", stable: true},
		{name: "server lists differ", changeFile: windowsCompat, contents: `{"version":1,"servers":["v0.1.0-alpha.33"]}`, wantError: "server lists differ"},
		{name: "own tag missing", changeFile: linuxCompat, contents: `{"version":1,"servers":["v0.1.0-alpha.32"]}`, wantError: "server list must contain"},
		{name: "duplicate servers", changeFile: linuxCompat, contents: `{"version":1,"servers":["v0.1.0-alpha.33","v0.1.0-alpha.33"]}`, wantError: "invalid compat.json"},
		{name: "multiple compat objects", changeFile: windowsCompat, contents: `{"version":1,"servers":["v0.1.0-alpha.33"]} {}`, wantError: "invalid compat.json"},
		{name: "app mismatch", changeFile: windowsVersions, contents: `{"app_version":"0.1.0-alpha.32","helper_version":"0.1.0-alpha.33"}`, wantError: "versions.json does not match"},
		{name: "helper mismatch", changeFile: linuxVersions, contents: `{"app_version":"0.1.0-alpha.33","helper_version":"0.1.0-alpha.32","debian_version":"0.1.0~alpha.33"}`, wantError: "versions.json does not match"},
		{name: "Debian mismatch", changeFile: linuxVersions, contents: `{"app_version":"0.1.0-alpha.33","helper_version":"0.1.0-alpha.33","debian_version":"0.1.0-alpha.33"}`, wantError: "versions.json does not match"},
		{name: "missing metadata", changeFile: windowsVersions, wantError: "expected desktop-windows files"},
		{name: "unexpected desktop artifact file", changeFile: "desktop-deb/extra.txt", contents: "extra", wantError: "expected desktop-deb files"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tag, debianVersion := alphaTag, "0.1.0~alpha.33"
			if tt.stable {
				tag, debianVersion = "v0.1.0", "0.1.0"
			}
			f := makeFixture(t, tag, debianVersion)
			if tt.changeFile != "" {
				path := filepath.Join(f.artifacts, tt.changeFile)
				if tt.contents == "" {
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				} else {
					writeFile(t, path, tt.contents, 0o600)
				}
			}
			f.runStep(t, steps["attest"], tt.wantError)
			if tt.wantError == "" {
				f.checkManifest(t, debianVersion)
			}
		})
	}
}

func TestPublishRequiresChecksummedUpdateManifest(t *testing.T) {
	steps := loadWorkflow(t)
	for _, tt := range []struct{ name, wantError string }{
		{"complete", ""},
		{"missing", "missing update-manifest.json"},
		{"unlisted", "exact checksums.txt listing"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := makeFixture(t, alphaTag, "0.1.0~alpha.33")
			f.runStep(t, steps["attest"], "")
			if tt.name != "complete" {
				f.unlistManifest(t)
			}
			if tt.name == "missing" {
				if err := os.Remove(filepath.Join(f.work, "dist/update-manifest.json")); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Rename(filepath.Join(f.work, "dist"), filepath.Join(f.artifacts, "release-files")); err != nil {
				t.Fatal(err)
			}
			f.runStep(t, steps["publish"], tt.wantError)
		})
	}
}

func loadWorkflow(t *testing.T) map[string]string {
	t.Helper()
	version, err := exec.CommandContext(t.Context(), "yq", "--version").Output()
	if err != nil {
		t.Fatal(err)
	}
	args := []string{".", workflow}
	if strings.Contains(string(version), "mikefarah/yq") {
		args = []string{"-o=json", ".", workflow}
	}
	out, err := exec.CommandContext(t.Context(), "yq", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("reading release workflow: %v\n%s", err, out)
	}
	var wf struct {
		Jobs map[string]struct{ Steps []struct{ Run string } }
	}
	if err := json.Unmarshal(out, &wf); err != nil {
		t.Fatal(err)
	}
	steps := make(map[string]string)
	for _, name := range []string{"attest", "publish"} {
		job := wf.Jobs[name]
		if len(job.Steps) == 0 || job.Steps[0].Run == "" {
			t.Fatalf("workflow has no initial run step for %s", name)
		}
		steps[name] = job.Steps[0].Run
	}
	return steps
}

type fixture struct {
	work, artifacts, bin, tag string
}

func makeFixture(t *testing.T, tag, debianVersion string) fixture {
	t.Helper()
	f := fixture{work: t.TempDir(), artifacts: t.TempDir(), bin: t.TempDir(), tag: tag}
	writeFile(t, filepath.Join(f.bin, "gh"), string(readFile(t, "testdata/gh.sh")), 0o700)
	write := func(path, contents string) {
		t.Helper()
		writeFile(t, filepath.Join(f.artifacts, path), contents, 0o600)
	}
	app := strings.TrimPrefix(tag, "v")
	compat := fmt.Sprintf(`{"version":1,"servers":[%q,"v0.1.0-alpha.32"]}`, tag)
	write("desktop-deb/compat.json", compat)
	write("desktop-deb/versions.json", fmt.Sprintf(`{"app_version":%q,"helper_version":%q,"debian_version":%q}`, app, app, debianVersion))
	write("desktop-deb/conch-desktop_"+debianVersion+"_amd64.deb", "fixture Debian package\n")
	write("desktop-windows/compat.json", compat)
	write("desktop-windows/versions.json", fmt.Sprintf(`{"app_version":%q,"helper_version":%q}`, app, app))
	write("desktop-windows/Conch-"+app+"-unsigned-preview-setup.exe", "fixture Windows installer\n")
	write("android-apk/conch-android-"+tag+".apk", "fixture APK\n")
	for _, bin := range []string{"conchd", "conch"} {
		for _, platform := range []string{"linux_amd64", "linux_arm64", "darwin_arm64"} {
			write("go-dist/"+bin+"_"+tag+"_"+platform, "fixture executable\n")
		}
	}
	return f
}

func (f fixture) runStep(t *testing.T, run, wantError string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "bash", "-c", run) // #nosec G204 -- run is the checked-in workflow step under test.
	cmd.Dir = f.work
	cmd.Env = []string{
		"PATH=" + f.bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"LC_ALL=C", "FIXTURE_ARTIFACTS=" + f.artifacts, "GITHUB_RUN_ID=42",
		"GITHUB_RUN_ATTEMPT=1", "GITHUB_REPOSITORY=njdaniel/conch", "GITHUB_REF_NAME=" + f.tag,
		"EVIDENCE_GATES={}",
	}
	out, err := cmd.CombinedOutput()
	if wantError == "" {
		if err != nil {
			t.Fatalf("release step failed: %v\n%s", err, out)
		}
	} else if err == nil || !strings.Contains(string(out), wantError) {
		t.Fatalf("wanted refusal %q, got %v\n%s", wantError, err, out)
	}
}

func (f fixture) checkManifest(t *testing.T, debianVersion string) {
	t.Helper()
	dist := filepath.Join(f.work, "dist")
	data := readFile(t, filepath.Join(dist, "update-manifest.json"))
	manifest, err := updateschema.ParseUpdateManifestV1(data)
	if err != nil {
		t.Fatalf("strict manifest decode: %v\n%s", err, data)
	}
	if manifest.Tag != f.tag || len(manifest.Platforms) != 2 {
		t.Fatalf("wrong release tag or platforms: %+v", manifest)
	}
	app := strings.TrimPrefix(f.tag, "v")
	for i, want := range []struct {
		platform updateschema.UpdatePlatform
		asset    string
		debian   string
	}{
		{updateschema.UpdatePlatformLinuxX64, "conch-desktop_" + strings.ReplaceAll(debianVersion, "~", ".") + "_amd64.deb", debianVersion},
		{updateschema.UpdatePlatformWindowsX64, "Conch-" + app + "-unsigned-preview-setup.exe", ""},
	} {
		entry := manifest.Platforms[i]
		asset := readFile(t, filepath.Join(dist, want.asset))
		if entry.Platform != want.platform || entry.Asset != want.asset || entry.DebianVersion != want.debian ||
			entry.AppVersion != app || entry.HelperVersion != app || strings.Join(entry.Servers, " ") != f.tag+" v0.1.0-alpha.32" ||
			entry.SHA256 != fmt.Sprintf("%x", sha256.Sum256(asset)) || entry.Size != int64(len(asset)) {
			t.Errorf("unexpected %s entry: %+v", want.platform, entry)
		}
	}
	sums := string(readFile(t, filepath.Join(dist, "checksums.txt")))
	if !strings.Contains(sums, fmt.Sprintf("%x  update-manifest.json\n", sha256.Sum256(data))) ||
		strings.Contains(sums, "compat.json") || strings.Contains(sums, "versions.json") {
		t.Fatalf("unexpected checksums.txt:\n%s", sums)
	}
}

func (f fixture) unlistManifest(t *testing.T) {
	t.Helper()
	dist := filepath.Join(f.work, "dist")
	path := filepath.Join(dist, "checksums.txt")
	var sums strings.Builder
	for line := range strings.SplitSeq(string(readFile(t, path)), "\n") {
		if line != "" && !strings.HasSuffix(line, "  update-manifest.json") {
			sums.WriteString(line + "\n")
		}
	}
	writeFile(t, path, sums.String(), 0o600)
	// Keep the older evidence check satisfied so a missing manifest fixture
	// exercises the explicit file requirement even with otherwise valid sums.
	writeFile(t, filepath.Join(dist, "release-evidence.json"), fmt.Sprintf(
		`{"type":"release-evidence","version":1,"kind":"base","tag":%q,"candidate_sha256":"%x"}`,
		f.tag, sha256.Sum256([]byte(sums.String())),
	), 0o600)
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path) // #nosec G304 -- test fixture or generated output in a test-owned directory.
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func writeFile(t *testing.T, path, contents string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), mode); err != nil {
		t.Fatal(err)
	}
}

package update

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type decisionRepo struct {
	t   *testing.T
	dir string
	seq int
}

func newDecisionRepo(t *testing.T) *decisionRepo {
	t.Helper()
	dir := t.TempDir()
	r := &decisionRepo{t: t, dir: dir}
	r.git("init", "-q")
	r.git("config", "user.name", "Test")
	r.git("config", "user.email", "test@example.com")
	r.git("config", "commit.gpgsign", "false")
	return r
}

func (r *decisionRepo) git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = r.dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func (r *decisionRepo) commit(files ...string) string {
	r.t.Helper()
	r.seq++
	for _, name := range files {
		path := filepath.Join(r.dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			r.t.Fatalf("mkdir for %s: %v", name, err)
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			r.t.Fatalf("open %s: %v", name, err)
		}
		if _, err := f.WriteString(strings.Repeat("x", r.seq) + " " + name + "\n"); err != nil {
			f.Close()
			r.t.Fatalf("write %s: %v", name, err)
		}
		if err := f.Close(); err != nil {
			r.t.Fatalf("close %s: %v", name, err)
		}
	}
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "change")
	return r.git("rev-parse", "HEAD")
}

func runMacBuildDecision(t *testing.T, dir, event, before, after string) (bool, string) {
	t.Helper()
	script, err := filepath.Abs(filepath.Join("..", "scripts", "mac-build-needed.sh"))
	if err != nil {
		t.Fatalf("resolve script: %v", err)
	}
	cmd := exec.Command("sh", script, event, before, after)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("mac-build-needed.sh %s %s %s: %v\n%s", event, before, after, err, stderr.String())
	}
	switch got := strings.TrimSpace(stdout.String()); got {
	case "true":
		return true, stderr.String()
	case "false":
		return false, stderr.String()
	default:
		t.Fatalf("mac-build-needed.sh printed %q, want true or false", got)
		return false, ""
	}
}

func TestMacBuildDecision(t *testing.T) {
	t.Run("relevant push", func(t *testing.T) {
		for _, path := range []string{
			"macos/Sources/TaraApp/TaraApp.swift",
			".github/workflows/build.yml",
			"macos/scripts/ci-app.sh",
		} {
			t.Run(path, func(t *testing.T) {
				r := newDecisionRepo(t)
				base := r.commit("README.md")
				head := r.commit(path)
				build, reason := runMacBuildDecision(t, r.dir, "push", base, head)
				if !build {
					t.Errorf("push changing %s did not require the Mac build (reason: %s)", path, reason)
				}
				if strings.TrimSpace(reason) == "" {
					t.Error("the decision has no explanation")
				}
			})
		}
	})

	t.Run("moving a Swift file out of macos", func(t *testing.T) {
		r := newDecisionRepo(t)
		base := r.commit("macos/Sources/TaraApp/TaraApp.swift")
		r.git("mv", "macos/Sources/TaraApp/TaraApp.swift", "TaraApp.swift")
		r.git("commit", "-q", "-m", "move out of macos")
		head := r.git("rev-parse", "HEAD")
		build, reason := runMacBuildDecision(t, r.dir, "push", base, head)
		if !build {
			t.Errorf("moving a Swift file out of macos/ skipped the Mac build (reason: %s)", reason)
		}
	})

	t.Run("unrelated push", func(t *testing.T) {
		r := newDecisionRepo(t)
		base := r.commit("README.md")
		head := r.commit("docs/mac-app.md")
		build, reason := runMacBuildDecision(t, r.dir, "push", base, head)
		if build {
			t.Error("an unrelated push required the Mac build")
		}
		if !strings.Contains(reason, "no changes") {
			t.Errorf("skip reason = %q, want it to say no relevant files changed", reason)
		}
	})

	t.Run("unknown base", func(t *testing.T) {
		r := newDecisionRepo(t)
		base := r.commit("README.md")
		head := r.commit("docs/mac-app.md")
		cases := map[string]string{
			"zero sha":   "0000000000000000000000000000000000000000",
			"empty":      "",
			"missing id": strings.Repeat("a", 40),
		}
		for name, before := range cases {
			t.Run(name, func(t *testing.T) {
				build, reason := runMacBuildDecision(t, r.dir, "push", before, head)
				if !build {
					t.Errorf("push with %s base skipped the Mac build (base %q, head %s)", name, base, head)
				}
				if strings.TrimSpace(reason) == "" {
					t.Error("the decision has no explanation")
				}
			})
		}
	})

	t.Run("push of several commits", func(t *testing.T) {
		r := newDecisionRepo(t)
		base := r.commit("README.md")
		r.commit("macos/Sources/TaraApp/TaraApp.swift")
		head := r.commit("docs/mac-app.md")
		build, reason := runMacBuildDecision(t, r.dir, "push", base, head)
		if !build {
			t.Errorf("push of several commits with a Mac change skipped the Mac build (reason: %s)", reason)
		}

		r2 := newDecisionRepo(t)
		base2 := r2.commit("README.md")
		r2.commit("docs/mac-app.md")
		head2 := r2.commit("docs/architecture.md")
		if build, reason := runMacBuildDecision(t, r2.dir, "push", base2, head2); build {
			t.Errorf("push of several unrelated commits required the Mac build (reason: %s)", reason)
		}
	})

	t.Run("force push", func(t *testing.T) {
		r := newDecisionRepo(t)
		r.commit("README.md")
		branch := r.git("rev-parse", "--abbrev-ref", "HEAD")
		r.git("checkout", "-q", "-b", "side")
		side := r.commit("docs/mac-app.md")
		r.git("checkout", "-q", branch)
		head := r.commit("docs/architecture.md")
		build, reason := runMacBuildDecision(t, r.dir, "push", side, head)
		if !build {
			t.Errorf("push whose base is not an ancestor skipped the Mac build (reason: %s)", reason)
		}
	})

	t.Run("manual dispatch", func(t *testing.T) {
		r := newDecisionRepo(t)
		base := r.commit("README.md")
		head := r.commit("docs/mac-app.md")
		build, reason := runMacBuildDecision(t, r.dir, "workflow_dispatch", base, head)
		if !build {
			t.Errorf("manual dispatch skipped the Mac build (reason: %s)", reason)
		}
		build, reason = runMacBuildDecision(t, r.dir, "workflow_dispatch", "", "")
		if !build {
			t.Errorf("manual dispatch without a base skipped the Mac build (reason: %s)", reason)
		}
	})
}

func jobConcurrencyGroup(job string) string {
	for _, line := range strings.Split(job, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "group:") {
			return strings.TrimSpace(strings.TrimPrefix(trimmed, "group:"))
		}
	}
	return ""
}

func jobFailFast(job string) string {
	strategyIndent := -1
	childIndent := -1
	for _, line := range strings.Split(job, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if strategyIndent < 0 {
			if trimmed == "strategy:" {
				strategyIndent = indent
			}
			continue
		}
		if indent <= strategyIndent {
			break
		}
		if childIndent < 0 {
			childIndent = indent
		}
		if indent == childIndent && strings.HasPrefix(trimmed, "fail-fast:") {
			return strings.TrimSpace(strings.TrimPrefix(trimmed, "fail-fast:"))
		}
	}
	return ""
}

func TestBuildWorkflowMacCI(t *testing.T) {
	workflow := readRepoFile(t, ".github/workflows/build.yml")

	t.Run("concurrency only cancels Linux jobs", func(t *testing.T) {
		for _, line := range strings.Split(workflow, "\n") {
			if strings.HasPrefix(line, "concurrency:") || strings.HasPrefix(line, "cancel-in-progress:") {
				t.Fatalf("build.yml has a workflow-level concurrency setting: %q", line)
			}
		}

		testJob := workflowJob(workflow, "test")
		buildJob := workflowJob(workflow, "build")
		if testJob == "" || buildJob == "" {
			t.Fatal("build.yml is missing the Linux test or build job")
		}
		requireSubstrings(t, "test job", testJob, "concurrency:", "cancel-in-progress: true")
		requireSubstrings(t, "build job", buildJob, "concurrency:", "cancel-in-progress: true")

		testGroup := jobConcurrencyGroup(testJob)
		buildGroup := jobConcurrencyGroup(buildJob)
		if testGroup == "" || buildGroup == "" {
			t.Fatalf("concurrency groups are missing: test=%q build=%q", testGroup, buildGroup)
		}
		if testGroup == buildGroup {
			t.Errorf("test and build share concurrency group %q", testGroup)
		}
		if !strings.Contains(buildGroup, "matrix.goarch") {
			t.Errorf("build concurrency group %q does not separate matrix entries by goarch", buildGroup)
		}
		if !strings.Contains(testGroup, "test") || !strings.Contains(buildGroup, "build") {
			t.Errorf("concurrency groups do not name their jobs: test=%q build=%q", testGroup, buildGroup)
		}

		changesJob := workflowJob(workflow, "changes")
		macJob := workflowJob(workflow, "mac")
		if changesJob == "" || macJob == "" {
			t.Fatal("build.yml is missing the changes or mac job")
		}
		for name, job := range map[string]string{"changes": changesJob, "mac": macJob} {
			if strings.Contains(job, "concurrency:") || strings.Contains(job, "cancel-in-progress") {
				t.Errorf("the %s job has concurrency settings", name)
			}
		}

		rest := strings.Replace(workflow, testJob, "", 1)
		rest = strings.Replace(rest, buildJob, "", 1)
		if strings.Contains(rest, "cancel-in-progress") {
			t.Error("cancel-in-progress appears outside the Linux jobs")
		}
		if got := strings.Count(workflow, "cancel-in-progress: true"); got != 2 {
			t.Errorf("build.yml has %d cancel-in-progress: true lines, want 2 (one per Linux job)", got)
		}
	})

	t.Run("change detection", func(t *testing.T) {
		changesJob := workflowJob(workflow, "changes")
		if changesJob == "" {
			t.Fatal("build.yml has no changes job")
		}
		if strings.Contains(changesJob, "needs:") {
			t.Error("the changes job depends on another job")
		}
		requireSubstrings(t, "changes job", changesJob,
			"outputs:",
			"scripts/mac-build-needed.sh",
			"github.event_name",
			"github.event.before",
			"github.sha",
			"fetch-depth: 0",
			"GITHUB_STEP_SUMMARY",
			"GITHUB_OUTPUT",
		)
		if !strings.Contains(changesJob, "!= \"true\"") {
			t.Error("the changes job does not report why the Mac build was skipped")
		}
	})

	t.Run("mac job", func(t *testing.T) {
		macJob := workflowJob(workflow, "mac")
		if macJob == "" {
			t.Fatal("build.yml has no mac job")
		}
		if strings.Contains(macJob, "needs: test") || strings.Contains(macJob, "needs: build") {
			t.Error("the mac job depends on a Linux job")
		}
		requireSubstrings(t, "mac job", macJob,
			"needs: changes",
			"if: needs.changes.outputs.mac == 'true'",
			"runs-on: macos-26",
			"sh macos/scripts/ci-app.sh \"$version\" \"$ARCH\"",
			"COPYFILE_DISABLE=1",
			"tar -C build -czf",
			"upload-artifact@v7",
			"download-artifact@v7",
			"tar -xzf",
			"codesign --verify --strict",
			"test -x \"$app/Contents/MacOS/Tara\"",
		)
		if !hasMatrixItem(macJob, "arch: arm64") || !hasMatrixItem(macJob, "arch: amd64") {
			t.Error("the mac job does not build Tara.app for arm64 and amd64 (x86_64)")
		}
		if got := jobFailFast(macJob); got != "false" {
			t.Errorf("mac job fail-fast = %q, want false", got)
		}
		upload := strings.Index(macJob, "upload-artifact@v7")
		download := strings.Index(macJob, "download-artifact@v7")
		verify := strings.Index(macJob, "codesign --verify --strict")
		if upload < 0 || download < 0 || verify < 0 || upload > download || download > verify {
			t.Error("the mac job does not verify the artifact after uploading and unpacking it")
		}
	})
}

func TestReleaseWorkflowFailFast(t *testing.T) {
	release := readRepoFile(t, ".github/workflows/release.yml")
	job := workflowJob(release, "build")
	if job == "" {
		t.Fatal("release.yml has no build job")
	}
	if got := jobFailFast(job); got != "false" {
		t.Errorf("release build job fail-fast = %q, want false", got)
	}
}

func TestJobFailFastIgnoresNestedMatrixField(t *testing.T) {
	job := "    strategy:\n" +
		"      matrix:\n" +
		"        include:\n" +
		"          - arch: arm64\n" +
		"            fail-fast: false\n"
	if got := jobFailFast(job); got != "" {
		t.Errorf("jobFailFast matched a nested matrix field: %q", got)
	}
	direct := "    strategy:\n" +
		"      fail-fast: false\n" +
		"      matrix:\n" +
		"        include:\n" +
		"          - arch: arm64\n" +
		"            fail-fast: true\n"
	if got := jobFailFast(direct); got != "false" {
		t.Errorf("jobFailFast = %q, want direct fail-fast false", got)
	}
}

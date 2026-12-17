package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixtureGit(t *testing.T, args ...string) string {
	t.Helper()
	opts := []string{"-c", "user.name=Fixture", "-c", "user.email=test@example.invalid"}
	out, err := git(t.Context(), append(opts, args...)...)
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

func putSource(t *testing.T, name, text string) {
	t.Helper()
	if err := stageFile(".", name, []byte(text)); err != nil {
		t.Fatal(err)
	}
}

const (
	appFile  = "app/app.go"
	deleted  = "app/deleted.go"
	contract = "x/evmutil/types/ethermint_json/token.json"
)

func sourceFixture(t *testing.T) {
	t.Helper()
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("GIT_DIR", filepath.Join(root, ".git"))
	t.Setenv("GIT_WORK_TREE", root)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(root, ".git", "index"))
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	fixtureGit(t, "init", "-q", "-b", "candidate")
	putSource(t, "go.mod", "module fixture\n\ngo 1.22.8\n")
	putSource(t, ".gitignore", "app/ignored.go\n")
	for _, name := range []string{"go.sum", appFile, deleted, "client/api.go", "cmd/main.go", contract} {
		putSource(t, name, "original")
	}
	fixtureGit(t, "add", ".")
	fixtureGit(t, "commit", "-qm", "initial")
}

func staged(t *testing.T, ref string) source {
	t.Helper()
	src, err := stageSource(t.Context(), filepath.Join(t.TempDir(), "context"), ref)
	if err != nil {
		t.Fatal(err)
	}
	if err := src.fingerprint(); err != nil {
		t.Fatal(err)
	}
	return src
}

func TestStageSource(t *testing.T) {
	sourceFixture(t)
	const branch = "candidate"
	base := staged(t, branch)
	if base.commit != fixtureGit(t, "rev-parse", "HEAD") || base.digest != staged(t, "").digest {
		t.Fatal("clean checkout differs from the resolved revision")
	}

	for _, name := range []string{"app/ignored.go", "app/secret.json", "tests/other.go"} {
		putSource(t, name, "excluded")
	}
	if staged(t, "").digest != base.digest {
		t.Fatal("ignored or unrelated files entered the build context")
	}
	putSource(t, appFile, "modified")
	putSource(t, commonProbe, "untracked")
	if err := os.Remove(deleted); err != nil {
		t.Fatal(err)
	}
	work := staged(t, "")
	if work.commit != base.commit || work.digest == base.digest || staged(t, branch).digest != base.digest {
		t.Fatal("local edits must affect only the working tree fingerprint")
	}
	for name, want := range map[string]string{appFile: "modified", commonProbe: "untracked", contract: "original"} {
		got, err := os.ReadFile(filepath.Join(work.dir, name))
		if err != nil || string(got) != want {
			t.Fatalf("staged %s = %q, %v, want %q", name, got, err, want)
		}
	}
	if _, err := os.Stat(filepath.Join(work.dir, deleted)); !os.IsNotExist(err) {
		t.Fatalf("deleted source still in context: %v", err)
	}

	fixtureGit(t, "commit", "-qam", "move branch")
	if staged(t, branch).commit == base.commit || staged(t, base.commit).digest != base.digest {
		t.Fatal("moving the branch must leave its previous SHA reproducible")
	}
}

func TestStageRejectsSymlink(t *testing.T) {
	sourceFixture(t)
	if err := os.Symlink(filepath.Base(appFile), "app/link.go"); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, "add", "app/link.go")
	fixtureGit(t, "commit", "-qm", "symlink")
	for _, ref := range []string{"", "HEAD"} {
		if _, err := stageSource(t.Context(), filepath.Join(t.TempDir(), "context"), ref); err == nil {
			t.Errorf("accepted symlink in %q", ref)
		}
	}
}

func TestFingerprintIncludesInjectedProbe(t *testing.T) {
	sourceFixture(t)
	src := staged(t, "HEAD")
	before := src.digest
	if err := stageFile(src.dir, commonProbe, []byte("probe")); err != nil {
		t.Fatal(err)
	}
	if err := src.fingerprint(); err != nil || src.digest == before {
		t.Fatalf("shared probe must invalidate the old image: %v", err)
	}
}

func TestToolchain(t *testing.T) {
	for mod, want := range map[string]string{
		"go 1.27.5\n":                            "1.27.5",
		"go 1.22.0\ntoolchain go1.22.8 // pin\n": "1.22.8",
		"go 1.27\n":                              "",
		"// go 1.27.5\n":                         "",
	} {
		got, err := toolchain([]byte(mod))
		if got != want || (err != nil) != (want == "") {
			t.Errorf("toolchain(%q) = %q, %v, want %q", mod, got, err, want)
		}
	}
}

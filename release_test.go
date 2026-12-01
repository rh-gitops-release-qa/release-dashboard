package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Create a local repository; no remotes, existing clones or working user
// identity are needed by these tests.
func releaseFixture(t *testing.T, id, config string, csv ...string) (repo, sha string) {
	t.Helper()
	repo = t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
			"GIT_AUTHOR_NAME=Test", "GIT_COMMITTER_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.invalid", "GIT_COMMITTER_EMAIL=test@example.invalid"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %s (%v)", args[0], out, err)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	files := map[string]string{"BUILD": id + "\n", "config.yaml": config}
	if len(csv) == 1 {
		files[releaseCSVPath] = csv[0]
	}
	for name, contents := range files {
		if err := os.MkdirAll(filepath.Join(repo, filepath.Dir(name)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, name), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git("add", ".")
	git("commit", "-qm", "fixture")
	return repo, git("rev-parse", "HEAD")
}

func TestLoadReleasePinnedMerge(t *testing.T) {
	repo, rev := releaseFixture(t, "v1.2.3-10", `
release: {version: 'not a component version'}
sources:
  - {path: sources/server, url: 'https://example.invalid/server.git', ref: stable, commit: pinned}
  - {path: sources/other, url: 'https://example.invalid/other.git', ref: v2.0.0, commit: separate}
`)
	for _, name := range []string{"BUILD", "config.yaml"} {
		if err := os.Remove(filepath.Join(repo, name)); err != nil {
			t.Fatal(err)
		}
	}
	build := Build{ID: "1.2.3-10", Revision: rev, Components: map[string]Component{
		"server": {Version: "1.0.1", Digest: "image-digest", GoVersion: "1.22", BaseImage: "base", Commit: "resolved"},
		"keep":   {Version: "1.1"},
	}}
	if err := loadRelease(repo, &build); err != nil {
		t.Fatal(err)
	}
	want := map[string]Component{
		"server": {Version: "1.0.1", Digest: "image-digest", GoVersion: "1.22", BaseImage: "base", Commit: "resolved", Ref: "stable", SourceURL: "https://example.invalid/server.git"},
		"other":  {Commit: "separate", Ref: "v2.0.0", SourceURL: "https://example.invalid/other.git"},
		"keep":   {Version: "1.1"},
	}
	if !reflect.DeepEqual(build.Components, want) {
		t.Errorf("components = %#v; want %#v", build.Components, want)
	}
	if _, err := os.Stat(filepath.Join(repo, "BUILD")); !os.IsNotExist(err) {
		t.Fatal("loader changed worktree")
	}
}

func TestLoadReleaseRejectsBadPins(t *testing.T) {
	repo, rev := releaseFixture(t, "1.2.3-10", "sources: []\n")
	for _, tc := range []struct{ id, revision string }{
		{"1.2.3-1", rev}, {"1.2.3-10", "HEAD"}, {"1.2.3-10", rev[:8]}, {"1.2.3-10", strings.Repeat("0", 40)}, {"1.2-10", rev},
	} {
		b := Build{ID: tc.id, Revision: tc.revision}
		if err := loadRelease(repo, &b); err == nil {
			t.Errorf("accepted ID %s and revision %s", tc.id, tc.revision)
		}
	}
}

func TestLoadReleaseDuplicateSourceIsAtomic(t *testing.T) {
	repo, rev := releaseFixture(t, "1.2.3-1", "sources:\n  - {path: sources/ui, ref: main}\n  - {path: tools/ui, ref: stable}\n")
	b := Build{ID: "1.2.3-1", Revision: rev, Components: map[string]Component{"ui": {Version: "keep"}}}
	if err := loadRelease(repo, &b); err == nil {
		t.Fatal("ambiguous basename accepted")
	}
	if len(b.Components) != 1 || b.Components["ui"].Ref != "" || b.Components["ui"].Version != "keep" {
		t.Fatal("partial changes after error")
	}
}

func TestLoadReleaseRelatedImages(t *testing.T) {
	hex := strings.Repeat("a", 64)
	digest := "@sha256:" + hex
	config := `
sources:
  - {path: sources/operator, ref: main}
  - {path: sources/redis, ref: main}
  - {path: sources/shadow, ref: main}
  - {path: sources/shared, ref: main}
konfluxImages:
  - {name: operator, releaseRef: 'registry.invalid:5000/ns/operator'}
  - {name: shared, buildRef: 'quay.invalid/ns/shared'}
  - {name: shadow, releaseRef: 'quay.invalid/ns/shared'}
externalImages:
  - {name: redis, image: registry.invalid/rhel/redis-7}
`
	csv := fmt.Sprintf(`
spec:
  relatedImages:
    - {name: manager, image: 'registry.invalid:5000/ns/operator:release%[1]s'}
    - {name: manager_alias, image: 'registry.invalid:5000/ns/operator:release%[1]s'}
    - {name: redis_runtime, image: 'registry.invalid/rhel/redis-7%[1]s'}
    - {name: unknown, image: 'different.invalid/ns/operator%[1]s'}
    - {name: ambiguous, image: 'quay.invalid/ns/shared%[1]s'}
    - {name: tag_only, image: registry.invalid/ns/tag:latest}
`, digest)
	repo, rev := releaseFixture(t, "v1.2.3-1", config, csv)
	if err := os.Remove(filepath.Join(repo, releaseCSVPath)); err != nil {
		t.Fatal(err)
	}
	b := Build{ID: "1.2.3-1", Revision: rev}
	if err := loadRelease(repo, &b); err != nil {
		t.Fatal(err)
	}
	if len(b.Components) != 4 || b.Components["operator"].Digest != "" {
		t.Fatal("unexpected bundle data without ReadCSV")
	}
	b.ReadCSV = true
	if err := loadRelease(repo, &b); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"operator": "registry.invalid:5000/ns/operator:release" + digest,
		"redis":    "", "shared": "", "shadow": "",
		"image/redis":     "registry.invalid/rhel/redis-7" + digest,
		"image/unknown":   "different.invalid/ns/operator" + digest,
		"image/ambiguous": "quay.invalid/ns/shared" + digest,
	}
	got := map[string]string{}
	for key, c := range b.Components {
		got[key] = c.Digest
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("digests = %#v; want %#v", got, want)
	}
	if b.Components["operator"].Ref != "main" {
		t.Fatal("lost source metadata")
	}
}

func TestLoadReleaseConflictingPins(t *testing.T) {
	const config = `
sources: [{path: sources/operator}]
konfluxImages: [{name: operator, releaseRef: 'registry.invalid/ns/operator'}]
`
	one := "registry.invalid/ns/operator@sha256:" + strings.Repeat("a", 64)
	two := "registry.invalid/ns/operator@sha256:" + strings.Repeat("b", 64)
	for _, duplicate := range []bool{false, true} {
		next := "second"
		if duplicate {
			next = "first"
		}
		csv := fmt.Sprintf("spec:\n  relatedImages:\n    - {name: first, image: '%s'}\n    - {name: %s, image: '%s'}\n", one, next, two)
		repo, rev := releaseFixture(t, "1.2.3-2", config, csv)
		b := Build{ID: "1.2.3-2", Revision: rev, ReadCSV: true, Components: map[string]Component{"operator": {Digest: "supplied"}}}
		err := loadRelease(repo, &b)
		if (err != nil) != duplicate {
			t.Fatalf("duplicate=%v err=%v", duplicate, err)
		}
		if b.Components["operator"].Digest != "supplied" {
			t.Fatal("replaced supplied digest")
		}
		if duplicate {
			if len(b.Components) != 1 {
				t.Fatal("partial update on conflict")
			}
		} else if b.Components["image/first"].Digest != one || b.Components["image/second"].Digest != two {
			t.Fatal("did not preserve conflicting observations")
		}
	}
}

package repository

import (
	"os"
	"path/filepath"
	"testing"
)

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks not supported: %v", err)
	}
}

// TestFacts_SymlinkedGoModIsAnArtifact (#73): a go.mod that is a symlink to a
// file inside the project is an artifact under the link's path, so every
// dependency's declared_in names an artifact that exists.
func TestFacts_SymlinkedGoModIsAnArtifact(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"build/go.mod.real": goMod, "main.go": "package main\n"})
	symlink(t, filepath.Join("build", "go.mod.real"), filepath.Join(root, "go.mod"))

	facts, err := Facts(root, appWithImports(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	art, ok := facts.Artifacts["go.mod"]
	if !ok {
		t.Fatalf("symlinked go.mod is not an artifact; have %v", facts.Artifacts)
	}
	if art.Format != "gomod" || art.Path != "go.mod" {
		t.Errorf("go.mod artifact = %+v, want format gomod at path go.mod", art)
	}
	if len(facts.Dependencies) == 0 {
		t.Fatal("no dependencies read from the symlinked go.mod")
	}
	for _, d := range facts.Dependencies {
		if _, ok := facts.Artifacts[d.DeclaredIn]; !ok {
			t.Errorf("dependency %s declared_in %q is not an artifact", d.Name, d.DeclaredIn)
		}
	}
}

// TestDiscover_SymlinkOutsideProjectIsSkipped (#73): a symlink whose target is
// outside the project is not followed, so no file outside the project is read.
func TestDiscover_SymlinkOutsideProjectIsSkipped(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	writeTree(t, outside, map[string]string{"credentials": "secret\n"})
	writeTree(t, root, map[string]string{"README.md": "# app\n"})
	symlink(t, filepath.Join(outside, "credentials"), filepath.Join(root, "creds"))
	symlink(t, outside, filepath.Join(root, "linked-dir"))

	got, err := Discover(root, Options{CaptureText: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"creds", "linked-dir/credentials"} {
		if _, ok := got[p]; ok {
			t.Errorf("%s was captured: a symlink to outside the project", p)
		}
	}
	if _, ok := got["README.md"]; !ok {
		t.Error("README.md missing")
	}
}

// TestDiscover_SkipsTestdataAndGitFile (#78): discovery skips what the Go
// analysis skips (utils.IsVendored: vendor, testdata, .git), and an entry named
// .git also when it is a file (a git worktree or submodule).
func TestDiscover_SkipsTestdataAndGitFile(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"README.md":            "# app\n",
		"testdata/golden.json": "{}",
		"pkg/testdata/a.txtar": "-- a --\n",
		"vendor/x/LICENSE":     "MIT\n",
		".git":                 "gitdir: /Users/someone/src/app/.git/worktrees/wt\n",
		"sub/.git":             "gitdir: ../.git/modules/sub\n",
		"sub/config.yaml":      "a: 1\n",
		"notes/testdata.md":    "a file, not a testdata directory\n",
	})
	got, err := Discover(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"testdata/golden.json", "pkg/testdata/a.txtar", "vendor/x/LICENSE", ".git", "sub/.git"} {
		if _, ok := got[p]; ok {
			t.Errorf("%s was captured", p)
		}
	}
	for _, p := range []string{"README.md", "sub/config.yaml", "notes/testdata.md"} {
		if _, ok := got[p]; !ok {
			t.Errorf("%s is missing", p)
		}
	}
}

// TestDiscover_SkipsWholeOutputDirAndGraphFile (#77): the -o directory is
// skipped whole when it is inside the project (Python parity), and so is the
// graph.cypher that --emit neo4j writes without -o (GraphFile).
func TestDiscover_SkipsWholeOutputDirAndGraphFile(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"README.md":         "# app\n",
		"out/analysis.json": "{}",
		"out/other.txt":     "written by someone else\n",
		"graph.cypher":      "CREATE;",
	})
	opts := Options{OutputDir: filepath.Join(root, "out"), GraphFile: filepath.Join(root, "graph.cypher")}
	got, err := Discover(root, opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"out/analysis.json", "out/other.txt", "graph.cypher"} {
		if _, ok := got[p]; ok {
			t.Errorf("%s was captured", p)
		}
	}
	if _, ok := got["README.md"]; !ok {
		t.Error("README.md missing")
	}
}

// TestDiscover_OutputDirHoldingTheProjectIsNotSkippedWhole (#77): an -o or
// cache directory at or above the project root would empty the inventory, so
// only the output files in it are skipped.
func TestDiscover_OutputDirHoldingTheProjectIsNotSkippedWhole(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "app")
	writeTree(t, root, map[string]string{"README.md": "# app\n", "analysis.json": "{}"})
	got, err := Discover(root, Options{OutputDir: root, CacheDir: parent})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got["README.md"]; !ok {
		t.Errorf("inventory emptied by an -o / cache directory that holds the project: %v", got)
	}
	if _, ok := got["analysis.json"]; ok {
		t.Error("own analysis.json was captured")
	}
}

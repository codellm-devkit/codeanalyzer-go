package repository

import (
	"reflect"
	"testing"

	"github.com/codellm-devkit/codeanalyzer-go/internal/schema"
)

// replaceFacts runs Facts on a project with the given go.mod and go.sum, whose
// code imports the given paths.
func replaceFacts(t *testing.T, mod, sum string, imports ...string) map[string]schema.GoDependency {
	t.Helper()
	root := t.TempDir()
	writeTree(t, root, map[string]string{"go.mod": mod, "go.sum": sum, "main.go": "package main\n"})
	facts, err := Facts(root, appWithImports(imports...), Options{})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]schema.GoDependency{}
	for _, d := range facts.Dependencies {
		out[d.Name] = d
	}
	return out
}

// TestFacts_ModuleReplace (#68): with replace x => y v1.2.0, go.sum has only the
// replacement's lines. locked_version comes from them, replaced_by names the
// replacement, and name stays x, so the code's imports of x still match.
func TestFacts_ModuleReplace(t *testing.T) {
	deps := replaceFacts(t, `module example.com/app

go 1.25.0

require example.com/x v1.0.0

replace example.com/x => example.com/y v1.2.0
`, "example.com/y v1.2.0 h1:AAA=\nexample.com/y v1.2.0/go.mod h1:BBB=\n", "example.com/x/sub")

	want := schema.GoDependency{
		Name: "example.com/x", Ecosystem: "golang", Spec: "v1.0.0", Kind: "runtime", Direct: true,
		LockedVersion: "v1.2.0", LockedIn: "go.sum", ReplacedBy: "example.com/y@v1.2.0", DeclaredIn: "go.mod",
		ProvidesImports: []string{"example.com/x/sub"}, Prov: []string{"declared", "lockfile"},
	}
	if got := deps["example.com/x"]; !reflect.DeepEqual(got, want) {
		t.Errorf("dependency:\n got  %+v\n want %+v", got, want)
	}
}

// TestFacts_LocalReplace (#68): a dependency replaced by a local directory is
// kept, marked local: replaced_by is the path, prov has "replace", and it has
// no locked_version (there is no version and no go.sum line).
func TestFacts_LocalReplace(t *testing.T) {
	deps := replaceFacts(t, `module example.com/app

go 1.25.0

require example.com/x v1.0.0

replace example.com/x => ../x
`, "example.com/x v1.0.0 h1:AAA=\nexample.com/x v1.0.0/go.mod h1:BBB=\n")

	got := deps["example.com/x"]
	if got.ReplacedBy != "../x" || got.LockedVersion != "" || got.LockedIn != "" ||
		!reflect.DeepEqual(got.Prov, []string{"declared", "replace"}) {
		t.Errorf("local replace: got replaced_by %q, locked %q in %q, prov %v; want ../x, none, [declared replace]",
			got.ReplacedBy, got.LockedVersion, got.LockedIn, got.Prov)
	}
}

// TestFacts_TwoReplaces (#68): Go's rule. A version-specific replace applies
// only to that version and wins over a version-less one.
func TestFacts_TwoReplaces(t *testing.T) {
	deps := replaceFacts(t, `module example.com/app

go 1.25.0

require (
	example.com/a v1.0.0
	example.com/b v1.2.0
)

replace (
	example.com/a v1.0.0 => example.com/a v1.0.1
	example.com/a => example.com/a v9.0.0
	example.com/b v1.5.0 => example.com/b v1.6.0
)
`, "")

	if got := deps["example.com/a"].ReplacedBy; got != "example.com/a@v1.0.1" {
		t.Errorf("a: replaced_by %q, want the version-specific example.com/a@v1.0.1", got)
	}
	if got := deps["example.com/b"].ReplacedBy; got != "" {
		t.Errorf("b: replaced_by %q, want none (the replace is for v1.5.0, b requires v1.2.0)", got)
	}
}

package neo4j

import (
	"reflect"
	"testing"

	"github.com/codellm-devkit/codeanalyzer-go/internal/schema"
)

// repoAnalysis is a minimal L1 analysis carrying only the repository layer:
// go.mod and go.sum artifacts, two dependencies (one locked, one not), and a
// nested tools/go.mod whose dependency its own tools/go.sum locks.
func repoAnalysis() *schema.Analysis {
	const app = "can://frontend/frontend"
	goMod := app + "/artifact/go.mod"
	goSum := app + "/artifact/go.sum"
	toolsMod := app + "/artifact/tools/go.mod"
	toolsSum := app + "/artifact/tools/go.sum"
	return &schema.Analysis{
		IdentityVersion: 2, SchemaVersion: schema.SchemaVersion, Language: schema.Language, MaxLevel: 1,
		Application: schema.Application{
			IdentityVersion: 2, ID: app, Kind: "application",
			Artifacts: map[string]schema.Artifact{
				"go.mod": {ID: goMod, Kind: "artifact", Path: "go.mod", Format: "gomod", Roles: []string{"dependency-manifest"},
					SizeBytes: 42, SHA256: "abc123", Source: "module frontend\n", Extraction: "full"},
				"go.sum":       {ID: goSum, Kind: "artifact", Path: "go.sum", Format: "gosum", Roles: []string{"lockfile"}, Extraction: "none"},
				"tools/go.mod": {ID: toolsMod, Kind: "artifact", Path: "tools/go.mod", Format: "gomod", Extraction: "none"},
				"tools/go.sum": {ID: toolsSum, Kind: "artifact", Path: "tools/go.sum", Format: "gosum", Extraction: "none"},
			},
			Dependencies: []schema.Dependency{
				{Name: "github.com/gorilla/mux", Ecosystem: "golang", Spec: "v1.8.0", Kind: "runtime", Direct: true,
					LockedVersion: "v1.8.0", LockedIn: goSum, DeclaredIn: goMod, Prov: []string{"declared", "lockfile"}},
				{Name: "golang.org/x/text", Ecosystem: "golang", Spec: "v0.14.0", Kind: "runtime", Direct: false,
					DeclaredIn: goMod, Prov: []string{"declared"}},
				{Name: "golang.org/x/tools", Ecosystem: "golang", Spec: "v0.52.0", Kind: "runtime", Direct: true,
					LockedVersion: "v0.52.0", LockedIn: toolsSum, DeclaredIn: toolsMod, Prov: []string{"declared", "lockfile"}},
				{Name: "example.com/x", Ecosystem: "golang", Spec: "v1.0.0", Kind: "runtime", Direct: true,
					LockedVersion: "v1.2.0", LockedIn: goSum, ReplacedBy: "example.com/y@v1.2.0", DeclaredIn: goMod,
					Prov: []string{"declared", "lockfile"}},
			},
		},
	}
}

func TestProject_RepositoryLayerRows(t *testing.T) {
	rows := Project(repoAnalysis())

	nodes := map[string]NodeRow{}
	for _, n := range rows.Nodes {
		nodes[n.Value] = n
	}

	goMod := nodes["can://frontend/frontend/artifact/go.mod"]
	if !hasLabel(goMod, LabelArtifact) || !hasLabel(goMod, MarkerLabel) {
		t.Errorf("artifact node labels = %v, want Artifact + %s (app-scoped)", goMod.Labels, MarkerLabel)
	}
	mux := nodes["pkg:golang/github.com/gorilla/mux"]
	if !hasLabel(mux, LabelPackage) || hasLabel(mux, MarkerLabel) {
		t.Errorf("package node labels = %v, want Package only (neutral, no marker)", mux.Labels)
	}

	edges := map[string][]EdgeRow{}
	for _, e := range rows.Edges {
		edges[e.Type] = append(edges[e.Type], e)
	}
	if len(edges[RelHasArtifact]) != 4 {
		t.Errorf("HAS_ARTIFACT edges = %d, want 4", len(edges[RelHasArtifact]))
	}

	decl := edges[RelDeclaresDependency]
	if len(decl) != 4 {
		t.Fatalf("DECLARES_DEPENDENCY edges = %d, want 4", len(decl))
	}
	for _, e := range decl {
		// #68: replaced_by rides the edge, only on a replaced dependency.
		if want := map[string]any{"pkg:golang/example.com/x": "example.com/y@v1.2.0"}[e.To.Value]; e.Props["replaced_by"] != want {
			t.Errorf("DECLARES_DEPENDENCY -> %s replaced_by = %v, want %v", e.To.Value, e.Props["replaced_by"], want)
		}
		if e.To.Label != LabelPackage || e.Key != "runtime" {
			t.Errorf("DECLARES_DEPENDENCY %s -> %s:%s _k=%q, want an artifact -> Package with _k runtime", e.From.Value, e.To.Label, e.To.Value, e.Key)
		}
	}

	// #72: each LOCKS edge comes from the go.sum named by the dependency's
	// locked_in, not from the root go.sum. Q2: the property is "version".
	const base = "can://frontend/frontend/artifact/"
	want := map[string]string{
		"pkg:golang/github.com/gorilla/mux": base + "go.sum",
		"pkg:golang/golang.org/x/tools":     base + "tools/go.sum",
		"pkg:golang/example.com/x":          base + "go.sum",
	}
	locks := edges[RelLocks]
	if len(locks) != len(want) {
		t.Fatalf("LOCKS edges = %d, want %d (one per locked dependency)", len(locks), len(want))
	}
	for _, e := range locks {
		if want[e.To.Value] != e.From.Value {
			t.Errorf("LOCKS %s -> %s, want %s -> %s", e.From.Value, e.To.Value, want[e.To.Value], e.To.Value)
		}
		if _, old := e.Props["locked_version"]; old || e.Props["version"] == nil {
			t.Errorf("LOCKS -> %s props = %v, want version and no locked_version", e.To.Value, e.Props)
		}
	}
}

// TestProject_ArtifactProperties (#81): :Artifact carries the JSON artifact's
// facts, as the Python and TypeScript projectors do, plus kind (TypeScript).
// Empty values are left out.
func TestProject_ArtifactProperties(t *testing.T) {
	nodes := map[string]NodeRow{}
	for _, n := range Project(repoAnalysis()).Nodes {
		nodes[n.Value] = n
	}
	goMod := nodes["can://frontend/frontend/artifact/go.mod"].Props
	want := Props{
		"kind": "artifact", "path": "go.mod", "format": "gomod", "roles": []string{"dependency-manifest"},
		"size_bytes": int64(42), "sha256": "abc123", "source": "module frontend\n", "extraction": "full",
	}
	for k, v := range want {
		if !reflect.DeepEqual(goMod[k], v) {
			t.Errorf("go.mod %s = %#v, want %#v", k, goMod[k], v)
		}
	}
	goSum := nodes["can://frontend/frontend/artifact/go.sum"].Props
	for _, k := range []string{"source", "sha256"} {
		if _, ok := goSum[k]; ok {
			t.Errorf("go.sum has empty %s, want it left out", k)
		}
	}
}

func TestProject_NoRepositoryLayerEmitsNoRows(t *testing.T) {
	a := repoAnalysis()
	a.Application.Artifacts, a.Application.Dependencies = nil, nil
	rows := Project(a)
	for _, n := range rows.Nodes {
		if hasLabel(n, LabelArtifact) || hasLabel(n, LabelPackage) {
			t.Errorf("repository node %v emitted without facts", n.Labels)
		}
	}
	for _, e := range rows.Edges {
		switch e.Type {
		case RelHasArtifact, RelDeclaresDependency, RelLocks:
			t.Errorf("repository edge %s emitted without facts", e.Type)
		}
	}
}

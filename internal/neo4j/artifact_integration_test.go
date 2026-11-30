//go:build neo4j_it

package neo4j

import (
	"context"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"

	"github.com/codellm-devkit/codeanalyzer-go/internal/schema"
)

// Live tests for the artifact reconcile (#70, Q4–Q6). Each builds a real
// analysis, gives it a repository layer, and pushes it with the streaming push.

// withRepo returns a with the artifacts named by paths (go.mod and go.sum are
// always there) and the dependencies named by deps, each declared in go.mod
// and locked in go.sum.
func withRepo(t *testing.T, paths []string, deps []string) *schema.Analysis {
	t.Helper()
	a := buildMultipackageL2(t)
	app := a.Application.ID
	a.Application.Artifacts = map[string]schema.Artifact{}
	for _, p := range append([]string{"go.mod", "go.sum"}, paths...) {
		a.Application.Artifacts[p] = schema.Artifact{ID: app + "/artifact/" + p, Kind: "artifact", Path: p, Format: "text", Extraction: "none"}
	}
	a.Application.Dependencies = nil
	for _, d := range deps {
		a.Application.Dependencies = append(a.Application.Dependencies, schema.Dependency{
			Name: d, Ecosystem: "golang", Spec: "v1.0.0", Kind: "runtime", Direct: true,
			LockedVersion: "v1.0.0", LockedIn: app + "/artifact/go.sum", DeclaredIn: app + "/artifact/go.mod",
			Prov: []string{"declared", "lockfile"},
		})
	}
	return a
}

func pushIT(t *testing.T, ctx context.Context, a *schema.Analysis, cfg BoltConfig) {
	t.Helper()
	if _, _, err := PushBolt(ctx, treeSource(a), cfg); err != nil {
		t.Fatalf("push: %v", err)
	}
}

func countIT(t *testing.T, ctx context.Context, cfg BoltConfig, q string, params map[string]any) int {
	t.Helper()
	drv, err := neo4j.NewDriverWithContext(cfg.URI, neo4j.BasicAuth(cfg.User, cfg.Password, ""))
	if err != nil {
		t.Fatalf("driver: %v", err)
	}
	defer drv.Close(ctx)
	res, err := neo4j.ExecuteQuery(ctx, drv, q, params, neo4j.EagerResultTransformer, neo4j.ExecuteQueryWithDatabase(cfg.Database))
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return int(res.Records[0].Values[0].(int64))
}

// repoState counts what the reconcile changes: the config.yaml artifact, and
// the DECLARES_DEPENDENCY and LOCKS edges to golang.org/x/text.
func repoState(t *testing.T, ctx context.Context, cfg BoltConfig, app string) (config, declares, locks int) {
	t.Helper()
	p := map[string]any{"cfg": app + "/artifact/config.yaml", "pkg": schema.PackageID("golang", "golang.org/x/text")}
	config = countIT(t, ctx, cfg, "MATCH (n:Artifact {id: $cfg}) RETURN count(n)", p)
	declares = countIT(t, ctx, cfg, "MATCH (:Artifact)-[r:DECLARES_DEPENDENCY]->(:Package {id: $pkg}) RETURN count(r)", p)
	locks = countIT(t, ctx, cfg, "MATCH (:Artifact)-[r:LOCKS]->(:Package {id: $pkg}) RETURN count(r)", p)
	return
}

// seed pushes the "before" state eagerly: config.yaml, and two dependencies.
func seed(t *testing.T, ctx context.Context, cfg BoltConfig) string {
	t.Helper()
	before := withRepo(t, []string{"config.yaml"}, []string{"github.com/gorilla/mux", "golang.org/x/text"})
	eager := cfg
	eager.Eager, eager.FullRun = true, true
	pushIT(t, ctx, before, eager)
	app := before.Application.ID
	if c, d, l := repoState(t, ctx, cfg, app); c != 1 || d != 1 || l != 1 {
		t.Fatalf("seed: config %d, DECLARES_DEPENDENCY %d, LOCKS %d; want 1 each", c, d, l)
	}
	return app
}

// after is the "after" state: config.yaml deleted, golang.org/x/text removed.
func after(t *testing.T) *schema.Analysis {
	return withRepo(t, nil, []string{"github.com/gorilla/mux"})
}

func TestIntegration_EagerPushRemovesVanishedArtifacts(t *testing.T) {
	ctx := context.Background()
	cfg := itConfig(t)
	app := seed(t, ctx, cfg)

	eager := cfg
	eager.Eager, eager.FullRun = true, true
	pushIT(t, ctx, after(t), eager)
	if c, d, l := repoState(t, ctx, cfg, app); c != 0 || d != 0 || l != 0 {
		t.Errorf("after an eager push: config %d, DECLARES_DEPENDENCY %d, LOCKS %d; want 0 each", c, d, l)
	}
	if n := countIT(t, ctx, cfg, "MATCH (:GoApplication {id: $app})-[:HAS_ARTIFACT]->(n:Artifact:GoCanNode) RETURN count(n)",
		map[string]any{"app": app}); n != 2 {
		t.Errorf("artifacts after an eager push = %d, want 2 (go.mod, go.sum)", n)
	}
}

func TestIntegration_LazyPushKeepsVanishedArtifacts(t *testing.T) {
	ctx := context.Background()
	cfg := itConfig(t)
	app := seed(t, ctx, cfg)

	lazy := cfg
	lazy.FullRun = true
	pushIT(t, ctx, after(t), lazy)
	if c, d, l := repoState(t, ctx, cfg, app); c != 1 || d != 1 || l != 1 {
		t.Errorf("after a lazy push: config %d, DECLARES_DEPENDENCY %d, LOCKS %d; want 1 each (lazy never deletes)", c, d, l)
	}
}

// TestIntegration_EagerPushKeepsSharedArtifact (Q5): a sibling analyzer's claim
// on an artifact survives an eager Go push that no longer has the artifact,
// and so does its dependency edge on a kept artifact.
func TestIntegration_EagerPushKeepsSharedArtifact(t *testing.T) {
	ctx := context.Background()
	cfg := itConfig(t)
	app := seed(t, ctx, cfg)
	const py = "can://it-sibling/py"
	p := map[string]any{"py": py, "cfg": app + "/artifact/config.yaml", "mod": app + "/artifact/go.mod"}
	runIT(t, ctx, cfg, "MERGE (a:PyApplication {id: $py}) WITH a "+
		"MATCH (c:Artifact {id: $cfg}), (m:Artifact {id: $mod}) "+
		"MERGE (a)-[:HAS_ARTIFACT]->(c) "+
		"MERGE (m)-[:DECLARES_DEPENDENCY]->(:Package {id: 'pkg:pypi/requests'})", p)
	t.Cleanup(func() {
		runIT(t, ctx, cfg, "MATCH (n) WHERE n.id IN [$py, 'pkg:pypi/requests'] DETACH DELETE n", p)
	})

	eager := cfg
	eager.Eager, eager.FullRun = true, true
	pushIT(t, ctx, after(t), eager)

	if n := countIT(t, ctx, cfg, "MATCH (:PyApplication {id: $py})-[:HAS_ARTIFACT]->(c:Artifact {id: $cfg}) RETURN count(c)", p); n != 1 {
		t.Errorf("the sibling's config.yaml artifact or its HAS_ARTIFACT is gone (count %d)", n)
	}
	if n := countIT(t, ctx, cfg, "MATCH (c:Artifact:GoCanNode {id: $cfg}) RETURN count(c)", p); n != 0 {
		t.Errorf("config.yaml keeps the Go claim after Go no longer has it")
	}
	if n := countIT(t, ctx, cfg, "MATCH (:Artifact {id: $mod})-[r:DECLARES_DEPENDENCY]->(:Package {id: 'pkg:pypi/requests'}) RETURN count(r)", p); n != 1 {
		t.Errorf("the sibling's DECLARES_DEPENDENCY on go.mod is gone")
	}
}

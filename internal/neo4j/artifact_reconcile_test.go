package neo4j

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// The :Artifact node is shared with the sibling analyzers (#70, Q5). An eager
// full push must not delete it wholesale. It deletes only the Go-owned edges on
// the app's artifacts, then releases the artifacts this run no longer has: it
// removes the :GoCanNode claim and deletes the node only when no analyzer still
// has a HAS_ARTIFACT edge to it. A lazy push and a -t push reconcile nothing.

func TestEagerPurge_SkipsArtifacts(t *testing.T) {
	q, _ := eagerPurgeQuery("can://app/app")
	if !strings.Contains(q, "NOT n:"+LabelArtifact) {
		t.Errorf("eager purge deletes shared :Artifact nodes: %q", q)
	}
}

func TestReconcileQueries_AreScoped(t *testing.T) {
	q, p := purgeArtifactEdgesQuery("can://app/app")
	if p["pre"] != "can://app/app/artifact/" {
		t.Errorf("purgeArtifactEdges prefix = %v, want the app's artifact prefix", p["pre"])
	}
	for _, want := range []string{"t.id STARTS WITH $pre", "s:" + LabelApplication, "'pkg:golang/'", "IN TRANSACTIONS"} {
		if !strings.Contains(q, want) {
			t.Errorf("purgeArtifactEdges lacks %q: %q", want, q)
		}
	}
	if strings.Contains(q, "DETACH DELETE") {
		t.Errorf("purgeArtifactEdges deletes nodes: %q", q)
	}

	rq, rp := releaseVanishedArtifactsQuery("can://app/app", []string{"can://app/app/artifact/go.mod"})
	assertScoped(t, "releaseVanishedArtifacts", strings.ReplaceAll(rq, "$pre", "$p"), map[string]any{"p": rp["pre"]})
	for _, want := range []string{"NOT n.id IN $keep", "REMOVE n:" + MarkerLabel, "NOT ()-[:" + RelHasArtifact + "]->(n)", "IN TRANSACTIONS"} {
		if !strings.Contains(rq, want) {
			t.Errorf("releaseVanishedArtifacts lacks %q: %q", want, rq)
		}
	}
	if keep, _ := rp["keep"].([]string); !slices.Equal(keep, []string{"can://app/app/artifact/go.mod"}) {
		t.Errorf("releaseVanishedArtifacts keep = %v", rp["keep"])
	}
}

// TestBolt_ReconcileOnlyOnEagerFullRuns (Q4): the reconcile runs on an eager
// full push, before the first artifact MERGE, with every artifact id of the
// run as keep. A lazy push and an eager -t push run no reconcile statement.
func TestBolt_ReconcileOnlyOnEagerFullRuns(t *testing.T) {
	a := repoAnalysis()
	var arts []string
	for _, art := range a.Application.Artifacts {
		arts = append(arts, art.ID)
	}
	slices.Sort(arts)

	for _, tc := range []struct {
		name      string
		cfg       BoltConfig
		reconcile bool
	}{
		{"eager full", BoltConfig{Eager: true, FullRun: true}, true},
		{"lazy full", BoltConfig{FullRun: true}, false},
		{"eager -t", BoltConfig{Eager: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &fakeDB{}
			if _, _, err := streamGraph(treeSource(a), newBoltWriter(context.Background(), db, a.Application.ID, tc.cfg)); err != nil {
				t.Fatal(err)
			}
			edgesAt, releaseAt, firstArtifact := -1, -1, -1
			for i, st := range db.writes {
				switch {
				case strings.Contains(st.q, "DECLARES_DEPENDENCY|LOCKS"):
					edgesAt = i
				case strings.Contains(st.q, "REMOVE n:"+MarkerLabel):
					releaseAt = i
					keep, _ := st.params["keep"].([]string)
					if got := slices.Sorted(slices.Values(keep)); !slices.Equal(got, arts) {
						t.Errorf("keep = %v, want every artifact of the run %v", got, arts)
					}
				case firstArtifact < 0 && strings.Contains(st.q, "MERGE (n:"+LabelArtifact):
					firstArtifact = i
				}
			}
			if !tc.reconcile {
				if edgesAt >= 0 || releaseAt >= 0 {
					t.Errorf("reconcile ran (edges %d, release %d)", edgesAt, releaseAt)
				}
				return
			}
			if edgesAt < 0 || releaseAt < 0 || firstArtifact < 0 {
				t.Fatalf("missing statement: edges %d, release %d, artifact MERGE %d", edgesAt, releaseAt, firstArtifact)
			}
			if !(edgesAt < releaseAt && releaseAt < firstArtifact) {
				t.Errorf("order: edges %d, release %d, artifact MERGE %d; want edges < release < MERGE", edgesAt, releaseAt, firstArtifact)
			}
		})
	}
}

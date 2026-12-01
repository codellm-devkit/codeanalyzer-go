package neo4j

import (
	"testing"

	"github.com/codellm-devkit/codeanalyzer-go/internal/schema"
)

// The streaming push stages a row with the module that owns it. A cross-file
// method is projected while its receiver's module is projected, but its declaring
// file owns it. These tests cover both orders: the declaring file staged after
// the receiver's file (the rows wait for its stage) and before it (the rows go
// to owned).

const xfMod = "module example.com/xf\n\ngo 1.25.0\n"

// xfLayouts are the two file orders. The method M on T is declared in b.go in both.
var xfLayouts = []struct {
	name, typeFile string
}{
	{"declaring file after receiver", "a.go"},
	{"declaring file before receiver", "z.go"},
}

func xfAnalysis(t *testing.T, typeFile, method string) *schema.Analysis {
	t.Helper()
	return analyzeXF(t, map[string]string{
		"go.mod": xfMod,
		typeFile: "package xf\n\ntype T struct{ n int }\n",
		"b.go":   "package xf\n\n" + method + "\n\nfunc helper(n int) int { return n }\n",
	})
}

// TestStreamPush_EagerKeepsCrossFileMethod (#46): on an eager push, no module
// purge runs after the cross-file method's rows are written.
func TestStreamPush_EagerKeepsCrossFileMethod(t *testing.T) {
	for _, l := range xfLayouts {
		t.Run(l.name, func(t *testing.T) {
			a := xfAnalysis(t, l.typeFile, "func (t *T) M() int { return helper(t.n) }")
			streamPushOrder(t, a, BoltConfig{Eager: true, FullRun: true})
		})
	}
}

// TestStreamPush_LazyFollowsDeclaringFile: on a lazy push, the cross-file
// method's rows are upserted when its declaring file changed, and skipped when
// only its receiver's file changed.
func TestStreamPush_LazyFollowsDeclaringFile(t *testing.T) {
	const methodID = "can://xf/xf/go/b.go/T/M"
	for _, l := range xfLayouts {
		t.Run(l.name, func(t *testing.T) {
			before := xfAnalysis(t, l.typeFile, "func (t *T) M() int { return helper(t.n) }")
			byModule, _, _ := partitionNodes(Project(before).Nodes)
			stored := map[string]string{}
			for m, ns := range byModule {
				stored[m] = moduleHash(ns)
			}
			push := func(t *testing.T, a *schema.Analysis) map[string]bool {
				t.Helper()
				hashes := map[string]string{}
				for m, h := range stored {
					hashes[m] = h
				}
				db := &fakeDB{hashes: hashes}
				pushStream(t, db, a, BoltConfig{})
				nodes, _ := db.pushed()
				return nodes
			}

			edited := xfAnalysis(t, l.typeFile, "func (t *T) M() int { return helper(t.n) + helper(2) }")
			nodes := push(t, edited)
			for _, id := range nodesUnder(Project(edited), methodID) {
				if !nodes[id] {
					t.Errorf("b.go changed, but %s was not upserted", id)
				}
			}

			receiverEdited := analyzeXF(t, map[string]string{
				"go.mod":   xfMod,
				l.typeFile: "package xf\n\n// T counts.\ntype T struct{ n int }\n",
				"b.go":     "package xf\n\nfunc (t *T) M() int { return helper(t.n) }\n\nfunc helper(n int) int { return n }\n",
			})
			if nodes := push(t, receiverEdited); nodes[methodID] {
				t.Errorf("only %s changed, but %s was upserted", l.typeFile, methodID)
			}
		})
	}
}

func pushStream(t *testing.T, db *fakeDB, a *schema.Analysis, cfg BoltConfig) {
	t.Helper()
	if _, _, err := streamGraph(treeSource(a), newBoltWriter(t.Context(), db, a.Application.ID, cfg)); err != nil {
		t.Fatal(err)
	}
}

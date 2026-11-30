//go:build neo4j_it

package neo4j

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/codellm-devkit/codeanalyzer-go/internal/schema"
)

// Live tests for the batched deletes (#61). They need a database with a small
// per-transaction memory limit, so an unbatched delete of a large module is
// refused:
//
//	docker run --rm -p7687:7687 -e NEO4J_AUTH=neo4j/testpass \
//	  -e NEO4J_db_memory_transaction_max=128m neo4j:5
//
// They skip when the database has no such limit.

// withBigModule adds bigModuleFunctions functions with bigModuleClosures
// closures each. Deleting them and their GO_DECLARES edges in one transaction
// needs more than the test limit; no node has more than about 600
// relationships, as in a real graph, so a batch of nodes stays small.
const (
	bigModuleFunctions = 600
	bigModuleClosures  = 100
)

// requireTxLimit skips the test unless the database limits the memory of one
// transaction (db.memory.transaction.max is not 0).
func requireTxLimit(t *testing.T, ctx context.Context, cfg BoltConfig) {
	t.Helper()
	n := countIT(t, ctx, cfg,
		"SHOW SETTINGS YIELD name, value WHERE name = 'db.memory.transaction.max' AND NOT value STARTS WITH '0' RETURN count(*)", nil)
	if n == 0 {
		t.Skip("set db.memory.transaction.max (for example 128m) to run the batched-delete tests")
	}
}

// withBigModule grows a's first module and sets its content_hash to hash.
func withBigModule(a *schema.Analysis, hash string) {
	k := firstModuleFile(a)
	m := a.Application.SymbolTable[k]
	if m.Functions == nil {
		m.Functions = map[string]schema.Callable{}
	}
	for i := range bigModuleFunctions {
		name := fmt.Sprintf("generated%d", i)
		fn := schema.Callable{ID: m.ID + "/" + name, Kind: "function", Signature: m.Package + "." + name,
			Callables: map[string]schema.Callable{}}
		for j := 1; j <= bigModuleClosures; j++ {
			c := fmt.Sprintf("closure_%d", j)
			fn.Callables[c] = schema.Callable{ID: fn.ID + "/" + c, Kind: "lambda", Signature: fn.Signature + "." + c}
		}
		m.Functions[name] = fn
	}
	m.ContentHash = hash
	a.Application.SymbolTable[k] = m
}

// An --eager -t push purges each changed module before it upserts it again.
// A large module must be purged in batches, not in one transaction.
func TestIntegration_EagerPartialPushPurgesLargeModuleInBatches(t *testing.T) {
	ctx := context.Background()
	cfg := itConfig(t)
	requireTxLimit(t, ctx, cfg)

	a := buildMultipackageL2(t)
	withBigModule(a, "before")
	full := cfg
	full.Eager, full.FullRun = true, true
	pushIT(t, ctx, a, full)
	t.Cleanup(func() { pushIT(t, ctx, buildMultipackageL2(t), full) })

	app := a.Application.ID
	gen := "MATCH (n:GoCallable) WHERE n.id STARTS WITH $p AND n.id CONTAINS '/generated' RETURN count(n)"
	p := map[string]any{"p": app + "/"}
	want := bigModuleFunctions * (1 + bigModuleClosures)
	if got := countIT(t, ctx, cfg, gen, p); got != want {
		t.Fatalf("seed: %d generated callables, want %d", got, want)
	}

	// The module changed and lost its generated functions.
	b := buildMultipackageL2(t)
	k := firstModuleFile(b)
	m := b.Application.SymbolTable[k]
	m.ContentHash = "after"
	b.Application.SymbolTable[k] = m
	partial := cfg
	partial.Eager = true
	pushIT(t, ctx, b, partial)

	if got := countIT(t, ctx, cfg, gen, p); got != 0 {
		t.Errorf("after the --eager -t push: %d generated callables, want 0 (the module purge removes them)", got)
	}
}

// firstModuleFile is the first symbol_table key, the module withBigModule grows.
func firstModuleFile(a *schema.Analysis) string {
	keys := make([]string, 0, len(a.Application.SymbolTable))
	for k := range a.Application.SymbolTable {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys[0]
}

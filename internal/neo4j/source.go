package neo4j

import (
	"iter"
	"maps"
	"slices"

	"github.com/codellm-devkit/codeanalyzer-go/internal/schema"
)

// Source is the payload as a module stream. *emit.Stream satisfies it.
// ParamIn, ParamOut and Degraded are valid only after one complete Modules walk.
type Source interface {
	Envelope() *schema.Analysis
	ModuleKeys() []string
	Modules() iter.Seq2[string, schema.Module]
	ParamIn() iter.Seq[schema.ParamEdge]
	ParamOut() iter.Seq[schema.ParamEdge]
	Degraded() []schema.Degraded
}

// TreeSource adapts an in-memory tree to a Source. Tests and Project use it.
func TreeSource(a *schema.Analysis) Source { return treeSource(a) }

type tree struct {
	a   *schema.Analysis
	env *schema.Analysis
}

func treeSource(a *schema.Analysis) *tree {
	env := *a
	env.Application.SymbolTable = nil
	env.Application.ParamIn = nil
	env.Application.ParamOut = nil
	env.Degraded = nil
	return &tree{a: a, env: &env}
}

func (t *tree) Envelope() *schema.Analysis { return t.env }

func (t *tree) ModuleKeys() []string {
	return slices.Sorted(maps.Keys(t.a.Application.SymbolTable))
}

func (t *tree) Modules() iter.Seq2[string, schema.Module] {
	return func(yield func(string, schema.Module) bool) {
		for _, k := range t.ModuleKeys() {
			if !yield(k, t.a.Application.SymbolTable[k]) {
				return
			}
		}
	}
}

func (t *tree) ParamIn() iter.Seq[schema.ParamEdge]  { return slices.Values(t.a.Application.ParamIn) }
func (t *tree) ParamOut() iter.Seq[schema.ParamEdge] { return slices.Values(t.a.Application.ParamOut) }
func (t *tree) Degraded() []schema.Degraded          { return t.a.Degraded }

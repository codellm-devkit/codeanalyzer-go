package emit

// L3 conformance gate for the emitter.
//
// L3 completes each callable's body (statement / branch / loop / switch /
// return / entry / exit nodes around the L1 call nodes) and adds the
// intra-callable cfg / cdg / ddg edge lists. These gates build a fixture
// through the real symbol-table builder, resolver and dataflow driver (the
// -a 3 wiring) and check:
//
//   - every callable with a body has @entry / @exit and a non-empty cfg
//   - no dangling endpoint: every cfg / cdg / ddg endpoint and every parent
//     is a key of the callable's own body; ddg prov is ["ssa"]
//   - every body node id is schema.GlobalOrdinal(callable id, key)
//   - json(-a 2) ⊆ json(-a 3), modulo the sanctioned additions
//   - spans slice to the statement text, cross-file methods included
//   - every side-table entry lands on an emitted callable

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/codellm-devkit/codeanalyzer-go/internal/dataflow"
	"github.com/codellm-devkit/codeanalyzer-go/internal/model"
	"github.com/codellm-devkit/codeanalyzer-go/internal/schema"
	"github.com/codellm-devkit/codeanalyzer-go/internal/semantic_analysis"
	"github.com/codellm-devkit/codeanalyzer-go/internal/syntactic_analysis"
)

type l3Fixture struct {
	st     map[string]model.GoFile
	l2, l3 *schema.Analysis
	res    map[dataflow.L3Key]dataflow.Result
}

var (
	l3Mu    sync.Mutex
	l3Cache = map[string]*l3Fixture{}
)

// buildL3 runs the -a 3 pipeline over testdata/<name> once and emits both the
// L2 and the L3 payload from the same resolved symbol table.
func buildL3(t *testing.T, name string) *l3Fixture {
	t.Helper()
	l3Mu.Lock()
	defer l3Mu.Unlock()
	if fx, ok := l3Cache[name]; ok {
		return fx
	}
	_, thisFile, _, _ := runtime.Caller(0)
	dir, err := filepath.Abs(filepath.Join(filepath.Dir(thisFile), "..", "..", "..", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	b := syntactic_analysis.NewSymbolTableBuilder(dir)
	st, err := b.Build(nil, true)
	if err != nil {
		t.Fatalf("symbol table build failed: %v", err)
	}
	cg := semantic_analysis.NewCallGraphBuilder(dir, b.Fset(), b.Pkgs())
	edges := cg.Build(st)
	app := &model.GoApplication{SymbolTable: st, CallGraph: edges, Externals: cg.Externals()}
	res := dataflow.Run(b.Fset(), b.L3Units(st), 3, 4)
	fx := &l3Fixture{
		st:  st,
		l2:  Emit(app, testIdentity(name), dir, 2, "gate-test", 3, nil, nil),
		l3:  Emit(app, testIdentity(name), dir, 3, "gate-test", 3, res, nil),
		res: res,
	}
	l3Cache[name] = fx
	return fx
}

// emitted is one callable of the output tree with its model source and the file its
// spans index.
type emitted struct {
	in       model.GoCallable
	out      schema.Callable
	declFile string
}

// pairCallables walks the model's symbol table and the output tree in parallel.
func pairCallables(st map[string]model.GoFile, out *schema.Analysis) []emitted {
	var all []emitted
	var walk func(c1 model.GoCallable, c2 schema.Callable, encl string)
	walk = func(c1 model.GoCallable, c2 schema.Callable, encl string) {
		file := encl
		if c2.SourceFile != "" {
			file = c2.SourceFile
		}
		all = append(all, emitted{c1, c2, file})
		for name, inner := range c1.InnerCallables {
			walk(inner, c2.Callables[name], file)
		}
	}
	for path, f := range st {
		mod := out.Application.SymbolTable[path]
		for sig, fn := range f.Functions {
			walk(fn, mod.Functions[sig], path)
		}
		for tn, ty := range f.Types {
			for sig, m := range ty.Methods {
				walk(m, mod.Types[tn].Callables[sig], path)
			}
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].out.ID < all[j].out.ID })
	return all
}

func TestGateL3_EveryCallableHasEntryExit(t *testing.T) {
	for name, floor := range map[string]int{"dataflow": 50, "multipackage": 10, "chi": 200} {
		gateEntryExit(t, name, floor)
	}
}

func gateEntryExit(t *testing.T, name string, floor int) {
	fx := buildL3(t, name)
	if fx.l3.MaxLevel != 3 || fx.l3.KLimit != 3 {
		t.Errorf("%s: envelope max_level=%d k_limit=%d, want 3, 3", name, fx.l3.MaxLevel, fx.l3.KLimit)
	}
	withBody := 0
	for _, e := range pairCallables(fx.st, fx.l3) {
		if e.in.Code == "" {
			continue // bodyless (interface method)
		}
		withBody++
		for _, k := range []string{"@entry", "@exit"} {
			if _, ok := e.out.Body[k]; !ok {
				t.Errorf("%s: no %s body node", e.out.ID, k)
			}
		}
		if len(e.out.Cfg) == 0 {
			t.Errorf("%s: empty cfg", e.out.ID)
		}
	}
	if withBody < floor {
		t.Errorf("%s: only %d callables with a body", name, withBody)
	}
}

func TestGateL3_EveryEdgeEndpointIsABodyKey(t *testing.T) {
	for name, floor := range map[string]int{"dataflow": 500, "chi": 5000} {
		fx := buildL3(t, name)
		edges := 0
		for _, e := range pairCallables(fx.st, fx.l3) {
			c := e.out
			in := func(list, k string) {
				if _, ok := c.Body[k]; !ok {
					t.Errorf("%s: %s endpoint %q is not a body key", c.ID, list, k)
				}
			}
			for _, g := range c.Cfg {
				in("cfg", g.Src)
				in("cfg", g.Dst)
			}
			for _, g := range c.Cdg {
				in("cdg", g.Src)
				in("cdg", g.Dst)
			}
			for _, g := range c.Ddg {
				in("ddg", g.Src)
				in("ddg", g.Dst)
				if len(g.Prov) != 1 || g.Prov[0] != "ssa" {
					t.Errorf("%s: ddg %v prov = %v, want [ssa]", c.ID, g, g.Prov)
				}
			}
			for k, n := range c.Body {
				if n.Parent != "" {
					in("parent of "+k, n.Parent)
				}
			}
			edges += len(c.Cfg) + len(c.Cdg) + len(c.Ddg)
		}
		if edges < floor {
			t.Errorf("%s: only %d edges", name, edges)
		}
		t.Logf("%s: %d cfg+cdg+ddg edges", name, edges)
	}
}

func TestGateL3_BodyNodeIDsAreGlobalOrdinals(t *testing.T) {
	fx := buildL3(t, "dataflow")
	for _, e := range pairCallables(fx.st, fx.l3) {
		for k, n := range e.out.Body {
			if want := schema.GlobalOrdinal(e.out.ID, k); n.ID != want {
				t.Errorf("%s body %s id = %q, want %q", e.out.ID, k, n.ID, want)
			}
		}
	}
	// Below L3 every body node carries the same id (R15, Python parity:
	// stamp_body_ids runs at L1); parent is still L3+ only.
	for _, e := range pairCallables(fx.st, fx.l2) {
		for k, n := range e.out.Body {
			if want := schema.GlobalOrdinal(e.out.ID, k); n.ID != want {
				t.Errorf("L2 %s body %s id = %q, want %q", e.out.ID, k, n.ID, want)
			}
			if n.Parent != "" {
				t.Errorf("L2 %s body %s carries parent %q", e.out.ID, k, n.Parent)
			}
		}
	}
	if fx.l2.KLimit != 0 {
		t.Errorf("L2 k_limit = %d, want absent", fx.l2.KLimit)
	}
}

// TestGateL3_SupersetOfL2 is the monotonicity gate: everything in the -a 2
// JSON is present and equal in the -a 3 JSON. The only sanctioned additions
// are new body nodes, cfg/cdg/ddg on a callable, parent on a body node and
// the envelope's k_limit; max_level is the level marker itself. A body node's
// id is emitted from L1 (R15), so an L1 node's id must be present and equal
// at L3 — it is no longer an allowed addition.
func TestGateL3_SupersetOfL2(t *testing.T) {
	for _, name := range []string{"dataflow", "multipackage"} {
		fx := buildL3(t, name)
		a, b := toAny(t, fx.l2), toAny(t, fx.l3)
		a["max_level"], b["max_level"] = nil, nil
		var errs []string
		subset("$", "", a, b, &errs)
		for i, e := range errs {
			if i == 20 {
				t.Errorf("%s: … %d more", name, len(errs)-20)
				break
			}
			t.Errorf("%s: %s", name, e)
		}
	}
}

func toAny(t *testing.T, a *schema.Analysis) map[string]any {
	t.Helper()
	data, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// subset records where a (the lower level) is not contained in b. parentKey
// is the map key a and b sit under, which tells the sanctioned additions
// apart: any new key in a "body" map, parent in a body node (an object under
// a body map), cfg/cdg/ddg in a callable (an object with a body), k_limit at
// the root.
func subset(path, parentKey string, a, b any, errs *[]string) {
	switch av := a.(type) {
	case map[string]any:
		bv, ok := b.(map[string]any)
		if !ok {
			*errs = append(*errs, fmt.Sprintf("%s: object became %T", path, b))
			return
		}
		for k, x := range av {
			y, ok := bv[k]
			if !ok {
				*errs = append(*errs, fmt.Sprintf("%s.%s missing at L3", path, k))
				continue
			}
			subset(path+"."+k, k, x, y, errs)
		}
		_, isCallable := av["body"]
		for k := range bv {
			if _, ok := av[k]; ok {
				continue
			}
			switch {
			case parentKey == "body":
			case path == "$" && k == "k_limit":
			case isCallable && (k == "cfg" || k == "cdg" || k == "ddg"):
			case k == "parent" && strings.Contains(path, ".body."):
			default:
				*errs = append(*errs, fmt.Sprintf("%s.%s: unsanctioned addition", path, k))
			}
		}
	case []any:
		bv, ok := b.([]any)
		if !ok || len(av) != len(bv) {
			*errs = append(*errs, fmt.Sprintf("%s: array changed", path))
			return
		}
		for i := range av {
			subset(fmt.Sprintf("%s[%d]", path, i), parentKey, av[i], bv[i], errs)
		}
	default:
		if a != b {
			*errs = append(*errs, fmt.Sprintf("%s: %v -> %v", path, a, b))
		}
	}
}

// TestGateL3_SpansSliceToStatementText: every L3 node's span slices its
// declaring module's source to text that starts with the construct's keyword,
// and every call node keeps its L1 span (R7). multipackage carries a method
// declared apart from its receiver type (Server.Describe in middleware.go).
func TestGateL3_SpansSliceToStatementText(t *testing.T) {
	prefixes := map[string][]string{
		"branch": {"if"},
		"loop":   {"for"},
		"switch": {"switch", "select"},
		"return": {"return"},
	}
	for _, name := range []string{"dataflow", "multipackage"} {
		fx := buildL3(t, name)
		l2 := map[string]schema.Callable{}
		for _, e := range pairCallables(fx.st, fx.l2) {
			l2[e.out.ID] = e.out
		}
		checked, crossFile := 0, 0
		for _, e := range pairCallables(fx.st, fx.l3) {
			src := fx.l3.Application.SymbolTable[e.declFile].Source
			for k, n := range e.out.Body {
				text := n.Span.Slice(src)
				switch n.Kind {
				case "entry", "exit":
					continue
				case "call":
					if l1 := l2[e.out.ID].Body[k]; l1.Span != n.Span {
						t.Errorf("%s call %s span %v, L1 %v", e.out.ID, k, n.Span, l1.Span)
					}
				case "statement":
					if strings.TrimSpace(text) == "" || text != strings.TrimSpace(text) {
						t.Errorf("%s %s statement span slices to %q", e.out.ID, k, text)
					}
				default:
					ok := false
					for _, p := range prefixes[n.Kind] {
						ok = ok || strings.HasPrefix(text, p)
					}
					if !ok {
						t.Errorf("%s %s (%s) span slices to %q", e.out.ID, k, n.Kind, text)
					}
				}
				if want := schema.LocalID(n.Span.Start[0], n.Span.Start[1]); n.Kind != "call" && !strings.HasPrefix(k, want) {
					t.Errorf("%s %s span starts at %s", e.out.ID, k, want)
				}
				checked++
				if e.out.SourceFile != "" {
					crossFile++
				}
			}
		}
		if checked < 10 {
			t.Errorf("%s: only %d nodes checked", name, checked)
		}
		if name == "multipackage" && crossFile == 0 {
			t.Error("multipackage: no cross-file method body node checked")
		}
	}
}

func TestEmitL3_NoOrphanSideTableEntries(t *testing.T) {
	fx := buildL3(t, "dataflow")
	seen := map[dataflow.L3Key]bool{}
	for _, e := range pairCallables(fx.st, fx.l3) {
		seen[dataflow.L3Key{Path: e.declFile, Signature: e.out.Signature}] = true
	}
	for k := range fx.res {
		if !seen[k] {
			t.Errorf("side-table entry %v matches no emitted callable", k)
		}
	}
	if len(fx.res) < 50 {
		t.Errorf("only %d side-table entries", len(fx.res))
	}
}

// TestGateL3_CrossFileClosureSourceFile (R19): a closure nests under its
// method, which nests under the receiver type's module (xfile/a.go), but its
// positions are in the method's declaring file (xfile/b.go). Every callable
// whose declaring file differs from its containing module carries
// source_file — closures and nested closures included — so the SDK's text
// recovery (symbol_table[source_file].source) slices the right file for the
// closure and for every body node inside it.
func TestGateL3_CrossFileClosureSourceFile(t *testing.T) {
	fx := buildL3(t, "dataflow")
	for _, out := range []*schema.Analysis{fx.l2, fx.l3} {
		mod := mustModule(t, out, "xfile/a.go")
		run, ok := mod.Types["T"].Callables["example.com/dataflow/xfile.T.Run"]
		if !ok {
			t.Fatalf("T.Run missing; types %v", keys(mod.Types))
		}
		add, ok := run.Callables["closure_1"]
		if !ok {
			t.Fatalf("closure_1 missing; have %v", keys(run.Callables))
		}
		inc, ok := add.Callables["closure_1"]
		if !ok {
			t.Fatalf("nested closure missing; have %v", keys(add.Callables))
		}
		src := mustModule(t, out, "xfile/b.go").Source
		for _, c := range []schema.Callable{run, add, inc} {
			if c.SourceFile != "xfile/b.go" {
				t.Errorf("L%d %s source_file = %q, want xfile/b.go", out.MaxLevel, c.ID, c.SourceFile)
			}
		}
		// Callable spans are line-level (the model records closure lines only), so
		// the slice starts at the line's first column: it holds the closure's
		// func literal from its opening to its closing brace.
		for _, w := range []struct {
			c    schema.Callable
			head string
		}{{add, "add := func(d int) int {"}, {inc, "inc := func() {"}} {
			text := strings.TrimSpace(w.c.Span.Slice(src))
			if !strings.HasPrefix(text, w.head) || !strings.HasSuffix(text, "}") {
				t.Errorf("L%d %s span over b.go slices to %q, want %q…}", out.MaxLevel, w.c.ID, text, w.head)
			}
		}
		if out.MaxLevel < 3 {
			continue
		}
		for _, w := range []struct {
			c    schema.Callable
			key  string
			text string
		}{{add, "6:3", "t.n += d"}, {add, "11:3", "return t.n"}, {inc, "8:4", "t.n++"}} {
			n, ok := w.c.Body[w.key]
			if !ok {
				t.Errorf("%s: no body node %s; have %v", w.c.ID, w.key, keys(w.c.Body))
				continue
			}
			if got := n.Span.Slice(src); !strings.HasPrefix(got, w.text) {
				t.Errorf("%s body %s over b.go slices to %q, want %q…", w.c.ID, w.key, got, w.text)
			}
		}
	}
	// The negative: a closure of a same-file function carries no source_file.
	fn := functionByName(t, mustModule(t, fx.l3, "flow/flow.go"), "Closure")
	for _, in := range fn.Callables {
		if in.SourceFile != "" {
			t.Errorf("%s: same-file closure carries source_file %q", in.ID, in.SourceFile)
		}
	}
}

// TestGateL3_GoStatementArgumentCalls: a call in a `go` statement's arguments
// is evaluated at the go statement, so at L3 it is a satellite whose parent is
// the go node (the launched call's key). GoArgs having a result at all shows
// the L1 and L3 call walks agree (a count mismatch leaves it at L1).
func TestGateL3_GoStatementArgumentCalls(t *testing.T) {
	fx := buildL3(t, "dataflow")
	key := dataflow.L3Key{Path: filepath.Join("flow", "flow.go"), Signature: "example.com/dataflow/flow.GoArgs"}
	if _, ok := fx.res[key]; !ok {
		t.Fatalf("no L3 result for %v (call-count mismatch?)", key)
	}
	fn := functionByName(t, mustModule(t, fx.l3, "flow/flow.go"), "GoArgs")
	for k, parent := range map[string]string{"534:5": "", "534:7": "534:5", "535:5": "", "535:27": "535:5"} {
		n, ok := fn.Body[k]
		if !ok {
			t.Errorf("GoArgs: no body node %s; have %v", k, keys(fn.Body))
			continue
		}
		if n.Kind != "call" || n.Parent != parent {
			t.Errorf("GoArgs %s kind=%q parent=%q, want call / %q", k, n.Kind, n.Parent, parent)
		}
	}
}

// TestGateL3_LineDirectiveRealPositions (#26): under //line directives the
// L3 body of linedir.Caller is built (its calls pair with their L1 keys by
// Lparen), its keys are real line:col, and every non-synthetic node's span
// slices module.source to its text.
func TestGateL3_LineDirectiveRealPositions(t *testing.T) {
	fx := buildL3(t, "dataflow")
	mod := mustModule(t, fx.l3, "linedir/linedir.go")
	c := functionByName(t, mod, "Caller")
	want := map[string]string{
		"@entry": "", "@exit": "",
		"13:2":  "os.Getenv(helper())",
		"13:12": "helper()",
		"15:2":  "helper()",
	}
	if got, w := strings.Join(sortedKeys(c.Body), ","), strings.Join(sortedKeys(want), ","); got != w {
		t.Fatalf("Caller body keys = %s, want %s", got, w)
	}
	for k, text := range want {
		if text == "" {
			continue
		}
		if got := c.Body[k].Span.Slice(mod.Source); got != text {
			t.Errorf("Caller %s span slices to %q, want %q", k, got, text)
		}
	}
	if len(c.Cfg) == 0 {
		t.Error("Caller: empty cfg")
	}
}

// TestSymbolTable_MethodDeclaredAboveItsType: a method declared above its
// receiver type in the same file is kept. It has its call site at L1, the
// call to f resolves at -a 2 (callee id and call_graph edge), and at -a 3 it
// has body nodes and a ddg.
func TestSymbolTable_MethodDeclaredAboveItsType(t *testing.T) {
	fx := buildL3(t, "dataflow")
	const sig = "example.com/dataflow/flow.early.Bump"

	find := func(out *schema.Analysis) (schema.Callable, bool) {
		for _, mod := range out.Application.SymbolTable {
			for _, ty := range mod.Types {
				for _, m := range ty.Callables {
					if strings.HasSuffix(m.ID, "/early/Bump") {
						return m, true
					}
				}
			}
		}
		return schema.Callable{}, false
	}

	bump, ok := find(fx.l2)
	if !ok {
		t.Fatalf("no callable %s under type early at -a 2", sig)
	}
	var call *schema.BodyNode
	for _, n := range bump.Body {
		n := n
		if n.Kind == "call" {
			call = &n
		}
	}
	if call == nil {
		t.Fatalf("%s has no call site", sig)
	}
	if call.Callee == nil || !strings.HasSuffix(*call.Callee, "/f") {
		t.Fatalf("call to f not resolved at -a 2: callee = %v", call.Callee)
	}
	sawEdge := false
	for _, e := range fx.l2.Application.CallGraph {
		if e.Src == bump.ID && e.Dst == *call.Callee {
			sawEdge = true
		}
	}
	if !sawEdge {
		t.Errorf("no call_graph edge %s -> %s", bump.ID, *call.Callee)
	}

	b3, ok := find(fx.l3)
	if !ok {
		t.Fatalf("no callable %s at -a 3", sig)
	}
	if _, ok := b3.Body["@entry"]; !ok {
		t.Errorf("%s has no @entry body node at -a 3 (keys %d)", sig, len(b3.Body))
	}
	if len(b3.Ddg) == 0 {
		t.Errorf("%s has no ddg at -a 3", sig)
	}
}

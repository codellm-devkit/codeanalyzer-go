package core_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/codellm-devkit/codeanalyzer-go/internal/core"
	"github.com/codellm-devkit/codeanalyzer-go/internal/options"
	v2 "github.com/codellm-devkit/codeanalyzer-go/internal/schema/v2"
	"github.com/codellm-devkit/codeanalyzer-go/internal/syntactic_analysis/v2emit"
)

// repeatedFuncProject declares two func init() and two func _() in one file,
// each with a closure that calls a helper of its own. Go permits any number of
// both per file; the symbol table gives the second one a ":2" suffix.
func repeatedFuncProject(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/rep\n\ngo 1.25.0\n",
		"main.go": "package rep\n\n" +
			"func a() {}\nfunc b() {}\nfunc c() {}\nfunc d() {}\n\n" +
			"func init() {\n\tf := func() { a() }\n\tf()\n}\n\n" +
			"func init() {\n\tg := func() { b() }\n\tg()\n}\n\n" +
			"func _() {\n\tf := func() { c() }\n\tf()\n}\n\n" +
			"func _() {\n\tg := func() { d() }\n\tg()\n}\n",
	}
	for rel, content := range files {
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestRepeatedFunc_ClosuresAndL3AreTheirOwn (#75, #76): the second init and the
// second _ get their own L3 body and cfg, and their closures are their own, not
// a copy of the first function's closure. No row is degraded.
func TestRepeatedFunc_ClosuresAndL3AreTheirOwn(t *testing.T) {
	dir := repeatedFuncProject(t)
	opts := options.AnalysisOptions{
		InputPath: dir, AppName: "rep", Level: options.LevelSDG,
		SkipTests: true, CacheDir: t.TempDir(), OutputDir: t.TempDir(),
	}
	an := core.New(opts)
	app, err := an.Analyze()
	if err != nil {
		t.Fatal(err)
	}
	identity, err := v2.ResolveIdentity("rep", nil)
	if err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(v2emit.Emit(app, identity, dir, int(opts.Level), "test", core.KLimit(opts), an.L3(), an.L4()))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if deg, ok := doc["degraded"]; ok {
		t.Errorf("degraded: %v", deg)
	}
	application := asMap(doc["application"])
	fns := asMap(asMap(asMap(application["symbol_table"])["main.go"])["functions"])

	const base = "can://rep/rep/go/main.go/"
	byID := map[string]map[string]any{}
	for _, f := range fns {
		byID[asMap(f)["id"].(string)] = asMap(f)
	}
	for _, name := range []string{"init", "init:2", "_", "_:2"} {
		fn, ok := byID[base+name]
		if !ok {
			t.Errorf("no function %s", name)
			continue
		}
		body := asMap(fn["body"])
		if _, ok := body["@entry"]; !ok {
			t.Errorf("%s: no @entry body node (no L3)", name)
		}
		if cfg, _ := fn["cfg"].([]any); len(cfg) == 0 {
			t.Errorf("%s: empty cfg", name)
		}
		cl := asMap(asMap(fn["callables"])["closure_1"])
		start, end := int(fn["start_line"].(float64)), int(fn["end_line"].(float64))
		for key, n := range asMap(cl["body"]) {
			if l, ok := asMap(n)["start_line"].(float64); ok && (int(l) < start || int(l) > end) {
				t.Errorf("%s/closure_1: body node %s at line %d is outside %s (lines %d-%d)", name, key, int(l), name, start, end)
			}
		}
	}

	// The init -> closure edges are VTA edges (f() is a call through a function
	// value). VTA gives no such edge for a func _(), on main as well, so the _
	// functions are checked through their closures' edges only.
	want := map[string]bool{
		base + "init/closure_1 -> " + base + "a":        false,
		base + "init:2/closure_1 -> " + base + "b":      false,
		base + "_/closure_1 -> " + base + "c":           false,
		base + "_:2/closure_1 -> " + base + "d":         false,
		base + "init -> " + base + "init/closure_1":     false,
		base + "init:2 -> " + base + "init:2/closure_1": false,
	}
	cg, _ := application["call_graph"].([]any)
	for _, e := range cg {
		edge := asMap(e)
		key := edge["src"].(string) + " -> " + edge["dst"].(string)
		if _, ok := want[key]; ok {
			want[key] = true
		} else if strings.Contains(key, "closure_1") {
			t.Errorf("unexpected closure edge %s", key)
		}
	}
	for edge, found := range want {
		if !found {
			t.Errorf("missing call-graph edge %s", edge)
		}
	}
}

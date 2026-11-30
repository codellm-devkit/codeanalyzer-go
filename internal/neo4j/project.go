package neo4j

import (
	"encoding/json"
	"iter"
	"sort"
	"strings"

	"github.com/codellm-devkit/codeanalyzer-go/internal/schema"
)

// Milestone M3: the pure projector. Project walks the canonical Analysis
// tree and emits a GraphRows bag — one graph node per tree/body node, keyed on
// its can:// id, with containment and every typed overlay as relationships. No
// I/O, no driver; both writers consume the result identically.
//
// The projector NEVER invents ids: it reads them off the stamped tree, so
// the graph and analysis.json join on one string (two-projection agreement).
// Node ids are can:// ids; the application segment is the outermost prefix of
// every id the app owns, which is what makes prefix scoping exact.
//
// Walk order (spine): application → per module (types → callables → fields →
// body nodes and the L3/L4 intra-callable overlay) → call_graph → imports →
// stand-in bodies → param edges. Every endpoint resolves to a declared node or
// an id-keyed :GoExternal ghost — nothing dangles.

// Project is the pure (tree) → GraphRows function. appID is analysis.Application.ID
// (the can://<namespace>/<app> root); it is read from the envelope, never recomposed.
func Project(a *schema.Analysis) GraphRows {
	src := treeSource(a)
	p := &projector{
		b:        NewRowBuilder(),
		analysis: src.Envelope(),
		modules:  keySet(src.ModuleKeys()),
		// Index of every emitted callable/type id, so call_graph endpoints and
		// body callees can tell a declared target from an external one.
		declared: collectDeclaredIDs(a),
	}
	p.projectApplication(src.Degraded())
	p.projectRepository()
	for _, m := range src.Modules() {
		p.projectModule(m)
	}
	p.projectCallGraph()
	p.projectStandIns()
	p.projectParamEdges(src.ParamIn(), src.ParamOut())
	return p.b.Finish()
}

type projector struct {
	b         *RowBuilder
	analysis  *schema.Analysis // the envelope: id, externals, call graph, repository
	modules   map[string]bool  // symbol_table keys, for the in-project import check
	declared  map[string]bool  // declared type and callable ids
	calleeIDs map[string]bool  // pass 1 only: @external body callees, which get a ghost later
}

// ─── application ─────────────────────────────────────────────────────────────

func (p *projector) projectApplication(degraded []schema.Degraded) {
	a := p.analysis
	p.b.Node(
		[]string{LabelApplication, MarkerLabel},
		"id", a.Application.ID,
		Props{
			"identity_version": a.IdentityVersion, "application_name": a.Application.ApplicationName, "name": a.Application.Name, "identity_namespace": a.Application.IdentityNamespace, "schema_version": a.SchemaVersion,
			"language":         a.Language,
			"max_level":        a.MaxLevel,
			"analyzer_name":    a.Analyzer.Name,
			"analyzer_version": a.Analyzer.Version,
			"degraded_json":    degradedJSON(degraded),
		},
		"", // the application root belongs to no single module
	)
}

// degradedJSON is the envelope's degraded[] (spec §4.15) as a JSON string,
// nil (pruned) when nothing degraded.
func degradedJSON(d []schema.Degraded) Value {
	if len(d) == 0 {
		return nil
	}
	data, err := json.Marshal(d)
	if err != nil {
		return nil
	}
	return string(data)
}

func (p *projector) appRef() NodeRef {
	return NodeRef{Label: LabelApplication, KeyProp: "id", Value: p.analysis.Application.ID}
}

// ─── repository layer (spec artifacts) ────────────────────────────────────

// projectRepository writes the artifact and dependency rows. An artifact is an
// app-scoped node (its id is a can:// id) hung off the application; a dependency
// is a neutral :Package keyed by its version-less purl, declared by the go.mod
// artifact and, when go.sum locks it, locked by the go.sum artifact.
func (p *projector) projectRepository() {
	arts := p.analysis.Application.Artifacts
	paths := make([]string, 0, len(arts))
	for path := range arts {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		art := arts[path]
		// The JSON artifact's facts, as the Python and TypeScript projectors
		// write them on the shared node (#81); kind as TypeScript does.
		ref := p.b.Node(
			[]string{LabelArtifact, MarkerLabel},
			"id", art.ID,
			Props{
				"kind": art.Kind, "path": art.Path, "format": art.Format, "roles": art.Roles,
				"size_bytes": art.SizeBytes, "sha256": emptyToNil(art.SHA256),
				"source": emptyToNil(art.Source), "extraction": emptyToNil(art.Extraction),
			},
			"", // an artifact belongs to no single module
		)
		p.b.Edge(RelHasArtifact, p.appRef(), ref, nil, "")
	}

	for _, dep := range p.analysis.Application.Dependencies {
		pkgRef := p.b.Node(
			[]string{LabelPackage},
			"id", schema.PackageID(dep.Ecosystem, dep.Name),
			Props{"ecosystem": dep.Ecosystem, "name": dep.Name},
			"",
		)
		declaredBy := NodeRef{Label: LabelArtifact, KeyProp: "id", Value: dep.DeclaredIn}
		p.b.Edge(RelDeclaresDependency, declaredBy, pkgRef,
			Props{"spec": dep.Spec, "direct": dep.Direct, "prov": dep.Prov, "replaced_by": emptyToNil(dep.ReplacedBy)}, dep.Kind)
		// The go.sum that locked it, by the id the JSON carries (#72).
		if dep.LockedVersion != "" && dep.LockedIn != "" {
			p.b.Edge(RelLocks, NodeRef{Label: LabelArtifact, KeyProp: "id", Value: dep.LockedIn}, pkgRef,
				Props{"version": dep.LockedVersion}, "")
		}
	}
}

// ─── module ──────────────────────────────────────────────────────────────────

func (p *projector) projectModule(m schema.Module) {
	modRef := p.b.Node(
		[]string{LabelModule, MarkerLabel},
		"id", m.ID,
		Props{
			"package":      m.Package,
			"source":       m.Source,
			"content_hash": emptyToNil(m.ContentHash),
			"span_json":    spanJSON(m.Span),
			"start_line":   spanLine(m.Span, true), "end_line": spanLine(m.Span, false),
		},
		m.ID,
	)
	p.b.Edge(RelHasModule, p.appRef(), modRef, nil, "")

	for _, t := range m.Types {
		p.projectType(modRef, m.ID, t)
	}
	for _, fn := range m.Functions {
		cRef := p.projectCallable(modRef, m.ID, fn)
		p.b.Edge(RelDeclares, modRef, cRef, nil, "")
	}
	p.projectImports(modRef, m)
}

// ─── type ─────────────────────────────────────────────────────────────────────

func (p *projector) projectType(modRef NodeRef, module string, t schema.Type) {
	tRef := p.b.Node(
		[]string{SymbolLabel, LabelType, MarkerLabel},
		"id", t.ID,
		Props{
			"kind":       t.Kind, // struct|interface|alias|defined (decision T1)
			"signature":  t.Signature,
			"span_json":  spanJSON(t.Span),
			"start_line": spanLine(t.Span, true), "end_line": spanLine(t.Span, false),
		},
		module,
	)
	p.b.Edge(RelDeclares, modRef, tRef, nil, "")

	// Embedding (explicit spine): deferred — a base type may be external.
	for _, baseID := range t.BaseTypes {
		p.b.EdgeToSymbol(RelEmbeds, tRef, SymbolLabel, "id", baseID, nil, "")
	}
	// Structural satisfaction (computed). The interfaces are in-tree type ids
	// the analyzer computed; still routed through the deferred path so a
	// satisfied-but-external interface never dangles.
	for _, ifaceID := range t.Interfaces {
		p.b.EdgeToSymbol(RelSatisfies, tRef, SymbolLabel, "id", ifaceID, nil, "")
	}

	// Struct fields.
	for _, f := range t.Fields {
		fRef := p.b.Node(
			[]string{LabelField, MarkerLabel},
			"id", f.ID,
			Props{"kind": f.Kind, "type": f.Type, "span_json": spanJSON(f.Span), "start_line": spanLine(f.Span, true), "end_line": spanLine(f.Span, false)},
			module,
		)
		p.b.Edge(RelHasField, tRef, fRef, nil, "")
	}

	// Methods nest under their receiver type (containment-by-receiver).
	for _, m := range t.Callables {
		// A method declared in another file is owned by that file's module: its text
		// (span, body) lives there, and its id carries that file's prefix. Owning it
		// by the receiver's module instead leaves a lazy push blind to edits in the
		// declaring file, since only the receiver's content hash decides what is
		// upserted. The node id is unchanged; only the row's owner moves.
		owner := module
		if m.SourceFile != "" {
			owner = schema.ModuleID(p.analysis.Application.ID, m.SourceFile)
		}
		mRef := p.projectCallable(tRef, owner, m)
		p.b.Edge(RelHasMethod, tRef, mRef, nil, "")
		// A method declared in another file is also declared by that file's module,
		// so "which file declares this method" is one query (spec go-ids § Amendment).
		if m.SourceFile != "" {
			declaring := NodeRef{Label: LabelModule, KeyProp: "id", Value: owner}
			p.b.Edge(RelDeclares, declaring, mRef, nil, "")
		}
	}
}

// ─── callable ─────────────────────────────────────────────────────────────────

// projectCallable emits a callable node (+ its body call nodes and nested
// closures) and returns its ref. The containment edge from the parent (DECLARES
// or HAS_METHOD) is the caller's responsibility, since it differs by parent kind.
func (p *projector) projectCallable(parentRef NodeRef, module string, c schema.Callable) NodeRef {
	cRef := p.b.Node(
		[]string{SymbolLabel, LabelCallable, MarkerLabel},
		"id", c.ID,
		Props{
			"kind":          c.Kind,
			"signature":     c.Signature,
			"return_type":   emptyToNil(c.ReturnType),
			"error_channel": stringsOrNil(c.ErrorChannel),
			"source_file":   emptyToNil(c.SourceFile), // only when ≠ nesting module (D8)
			"span_json":     spanJSON(c.Span),
			"start_line":    spanLine(c.Span, true), "end_line": spanLine(c.Span, false),
			"metrics_json": metricsJSON(c.Metrics),
		},
		module,
	)

	// Body call nodes (L1). Keyed by the global ordinal id (<callable-id>@<local>)
	// so graph and JSON body nodes land on one identity.
	for local, bn := range c.Body {
		p.projectBodyNode(cRef, module, c.ID, local, bn)
	}
	p.projectFlow(c)

	// Nested closures → GO_DECLARES (callable → closure).
	for _, inner := range c.Callables {
		innerRef := p.projectCallable(cRef, module, inner)
		p.b.Edge(RelDeclares, cRef, innerRef, nil, "")
	}
	return cRef
}

// projectBodyNode emits one body node of the callable (or, for a stand-in,
// the :GoExternal) at callableRef and its GO_HAS_BODY_NODE. module is the
// owning module, "" for a stand-in's vertices (shared, like the ghost).
func (p *projector) projectBodyNode(callableRef NodeRef, module, callableID, local string, bn schema.BodyNode) {
	// GlobalOrdinal, not callableID+"@"+local: synthetic keys ("@entry") already
	// carry the "@", and the JSON body node id uses the same rule.
	id := schema.GlobalOrdinal(callableID, local)
	// call_node is the parent statement's LOCAL key (JSON `parent` verbatim),
	// resolved against the owning callable — Python parity: codeanalyzer-python
	// projects node.parent unchanged and python-sdk's reconstruct maps call_node
	// straight back to parent (I6).
	var callNode Value
	if bn.Parent != "" {
		callNode = bn.Parent
	}
	bRef := p.b.Node(
		[]string{LabelBodyNode, MarkerLabel},
		"id", id,
		Props{
			"kind":         bn.Kind,
			"is_goroutine": boolOrNil(bn.IsGoroutine),
			"is_deferred":  boolOrNil(bn.IsDeferred),
			"span_json":    bodySpanJSON(bn.Span),
			"start_line":   spanLine(bn.Span, true), "end_line": spanLine(bn.Span, false),
			"call_node": callNode,
			// var is JSON `of`: set on L4 vertices only (pruned when empty).
			"var": emptyToNil(bn.Of),
		},
		module,
	)
	p.b.Edge(RelHasBodyNode, callableRef, bRef, nil, "")

	// A resolved callee (backfilled at L2) → GO_RESOLVES_TO. The callee is
	// already a resolved can:// id: a declared callable, or a library callee's
	// @external id, which routes to its ghost via callEndpoint.
	if bn.Callee != nil {
		_, external := p.analysis.Application.ExternalSymbols[*bn.Callee]
		if p.b.noEdges {
			// Pass 1: declared is not complete yet, so the ghost waits until
			// after the module walk. An @external id is never a declared id.
			if external {
				p.calleeIDs[*bn.Callee] = true
			}
			return
		}
		if p.declared[*bn.Callee] || external {
			p.b.Edge(RelResolvesTo, bRef, p.callEndpoint(*bn.Callee), nil, "")
		}
	}
}

// projectFlow emits a callable's intra-callable overlay: L3's cfg / cdg / ddg
// and L4's port ddg edges (prov reaching-defs / points-to) and summary. JSON
// edge endpoints are LOCAL body keys; the graph addresses :GoBodyNode by its
// global id, so each endpoint goes through schema.GlobalOrdinal. Parallel edges
// survive via _k: GO_CFG_NEXT per kind, GO_DDG per (var, prov).
func (p *projector) projectFlow(c schema.Callable) {
	ref := func(local string) NodeRef {
		return NodeRef{Label: LabelBodyNode, KeyProp: "id", Value: schema.GlobalOrdinal(c.ID, local)}
	}
	for _, e := range c.Cfg {
		p.b.Edge(RelCFGNext, ref(e.Src), ref(e.Dst), Props{"kind": e.Kind}, e.Kind)
	}
	for _, e := range c.Cdg {
		p.b.Edge(RelCDG, ref(e.Src), ref(e.Dst), nil, "")
	}
	for _, e := range c.Ddg {
		// Own the slice: the JSON tree stays untouched by later prop mutation.
		prov := append([]string(nil), e.Prov...)
		p.b.Edge(RelDDG, ref(e.Src), ref(e.Dst),
			Props{"var": e.Var, "prov": stringsOrNil(prov)},
			e.Var+"|"+strings.Join(prov, ","))
	}
	for _, e := range c.Summary {
		p.b.Edge(RelSummary, ref(e.Src), ref(e.Dst), nil, "")
	}
}

// ─── L4: stand-ins and param edges ───────────────────────────────────────────

// projectStandIns emits each library stand-in's body (its formal vertices,
// spec §6) as :GoBodyNode rows owned by the external's :GoExternal ghost —
// the same id-keyed node call_graph endpoints use — via GO_HAS_BODY_NODE.
// Stand-ins are app-scoped: their rows belong to no module.
func (p *projector) projectStandIns() {
	for id, ext := range p.analysis.Application.ExternalSymbols {
		if len(ext.Body) == 0 {
			continue
		}
		ghost := p.callEndpoint(id)
		for local, bn := range ext.Body {
			p.projectBodyNode(ghost, "", id, local, bn)
		}
	}
}

// projectParamEdges emits GO_PARAM_IN / GO_PARAM_OUT {var}, one row per JSON
// param_in / param_out edge.
func (p *projector) projectParamEdges(in, out iter.Seq[schema.ParamEdge]) {
	for e := range in {
		r := paramEdgeRow(RelParamIn, e)
		p.b.Edge(r.Type, r.From, r.To, r.Props, r.Key)
	}
	for e := range out {
		r := paramEdgeRow(RelParamOut, e)
		p.b.Edge(r.Type, r.From, r.To, r.Props, r.Key)
	}
}

// paramEdgeRow is the row of one param edge. Endpoints are body node ids
// already (the emitter minted them), addressed as :GoBodyNode.
func paramEdgeRow(rel string, e schema.ParamEdge) EdgeRow {
	ref := func(id string) NodeRef { return NodeRef{Label: LabelBodyNode, KeyProp: "id", Value: id} }
	return EdgeRow{Type: rel, From: ref(e.Src), To: ref(e.Dst), Props: Props{"var": e.Var}}
}

// ─── imports ──────────────────────────────────────────────────────────────────

// projectImports aggregates a module's imports into one GO_IMPORTS edge per
// resolved target. An import whose path names an in-tree module resolves to that
// :GoModule; otherwise it resolves to an id-keyed :GoExternal ghost (stdlib /
// third-party), which never dangles.
func (p *projector) projectImports(modRef NodeRef, m schema.Module) {
	appID := p.analysis.Application.ID
	for _, imp := range m.Imports {
		// Is the import path an in-project module? (symbol_table is keyed by
		// relative file path; Go imports name a package path, not a file — so an
		// in-project hit is rare and handled conservatively via the id space.)
		targetModuleID := schema.ModuleID(appID, imp.Path)
		if p.modules[imp.Path] {
			p.b.Edge(RelImports, modRef,
				NodeRef{Label: LabelModule, KeyProp: "id", Value: targetModuleID},
				Props{"alias": emptyToNil(imp.Alias)}, imp.Path)
			continue
		}
		// External/stdlib → :GoExternal ghost keyed by import path.
		ghostID := schema.ExternalID(appID, imp.Path, "")
		ghostRef := p.b.Node(
			[]string{SymbolLabel, LabelExternal, MarkerLabel},
			"id", ghostID,
			Props{"name": imp.Name, "path": imp.Path},
			"", // shared — belongs to no owning module
		)
		p.b.Edge(RelImports, modRef, ghostRef, Props{"alias": emptyToNil(imp.Alias)}, imp.Path)
	}
}

// ─── call graph ─────────────────────────────────────────────────────────────

// projectCallGraph emits the aggregated GO_CALLS edges. Endpoints are already
// can:// callable ids in the edge; a declared id resolves to its callable
// node, anything else to an id-keyed external ghost — so no GO_CALLS endpoint
// ever dangles.
func (p *projector) projectCallGraph() {
	for _, e := range p.analysis.Application.CallGraph {
		from := p.callEndpoint(e.Src)
		to := p.callEndpoint(e.Dst)
		p.b.Edge(RelCalls, from, to, Props{
			"weight": intOrNil(e.Weight),
			"prov":   stringsOrNil(e.Prov),
		}, "")
	}
}

// callEndpoint resolves a call endpoint id to a NodeRef. A declared callable
// addresses its node by the shared symbol label; an undeclared id is minted as
// an external ghost node (so the MATCH finds something at load time).
func (p *projector) callEndpoint(id string) NodeRef {
	ref := NodeRef{Label: SymbolLabel, KeyProp: "id", Value: id}
	if p.declared[id] {
		return ref
	}
	// Emit the ghost so the endpoint is a real node, not a dangling MATCH. A
	// library callee recorded in external_symbols carries its signature/module.
	props := Props{"name": lastSegment(id)}
	if ext, ok := p.analysis.Application.ExternalSymbols[id]; ok {
		props["name"] = ext.Name
		props["signature"] = ext.Signature
		props["module"] = ext.Module
	}
	p.b.Node([]string{SymbolLabel, LabelExternal, MarkerLabel}, "id", id, props, "")
	return ref
}

// ─── id collection ─────────────────────────────────────────────────────────

// collectDeclaredIDs walks the tree once to gather every declared type and
// callable id, so endpoint resolution can distinguish a declared target from an
// external one without emitting it twice.
func collectDeclaredIDs(a *schema.Analysis) map[string]bool {
	ids := make(map[string]bool)
	for _, m := range a.Application.SymbolTable {
		moduleDeclared(m, ids)
	}
	return ids
}

// moduleDeclared adds the type and callable ids that module m declares to into.
func moduleDeclared(m schema.Module, into map[string]bool) {
	var walkCallable func(c schema.Callable)
	walkCallable = func(c schema.Callable) {
		into[c.ID] = true
		for _, inner := range c.Callables {
			walkCallable(inner)
		}
	}
	for _, t := range m.Types {
		into[t.ID] = true
		for _, meth := range t.Callables {
			walkCallable(meth)
		}
	}
	for _, fn := range m.Functions {
		walkCallable(fn)
	}
}

// ─── flattening helpers ──────────────────────────────────────────────────────

// spanLine is a span's start or end line as a node property, nil (pruned) for the
// span-less synthetic nodes. Lines are 1-based, so a zero span is the absent one.
func spanLine(s schema.Span, start bool) Value {
	if s.Start[0] == 0 && s.End[0] == 0 {
		return nil
	}
	if start {
		return s.Start[0]
	}
	return s.End[0]
}

// spanJSON flattens a span to a compact JSON string property. (A span is a
// nested map, which Neo4j cannot store as a property, so it rides as *_json —
// the same approach the siblings use for variant-shaped fields.)
func spanJSON(s schema.Span) Value {
	data, err := json.Marshal(s)
	if err != nil {
		return nil
	}
	return string(data)
}

func metricsJSON(m map[string]int) Value {
	if len(m) == 0 {
		return nil
	}
	data, err := json.Marshal(m)
	if err != nil {
		return nil
	}
	return string(data)
}

// emptyToNil returns nil for "" so prune() drops the property (absence = no fact).
func emptyToNil(s string) Value {
	if s == "" {
		return nil
	}
	return s
}

// boolOrNil returns nil for false so a false flag is simply absent (matching the
// JSON omitempty on is_goroutine/is_deferred).
func boolOrNil(b bool) Value {
	if !b {
		return nil
	}
	return true
}

func intOrNil(n int) Value {
	if n == 0 {
		return nil
	}
	return n
}

func stringsOrNil(s []string) Value {
	if len(s) == 0 {
		return nil
	}
	return s
}

// lastSegment returns the final "/" or "@"-delimited segment of a can:// id,
// used as a human-readable signature/name fallback for ghosts.
func lastSegment(id string) string {
	last := id
	for i := len(id) - 1; i >= 0; i-- {
		if id[i] == '/' || id[i] == '@' {
			last = id[i+1:]
			break
		}
	}
	return last
}

// bodySpanJSON is spanJSON for a body node, nil for the span-less synthetic
// @entry / @exit (L3), whose JSON node has no span either.
func bodySpanJSON(s schema.Span) Value {
	if s == (schema.Span{}) {
		return nil
	}
	return spanJSON(s)
}

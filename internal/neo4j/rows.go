package neo4j

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Milestone M2: the output-agnostic row IR and the RowBuilder. GraphRows is a
// deterministic, deduped bag of nodes and edges with NO I/O and NO driver; both
// writers (cypher.go, bolt.go) consume the identical bag. The RowBuilder is the
// in-memory analog of Neo4j MERGE semantics — it mirrors MERGE … SET += props
// before any writer runs, so each writer just replays a clean, deduped result.
//
// Property values must be Neo4j-legal: primitives or homogeneous arrays of
// primitives. nil is PRUNED — in Neo4j an absent property IS null, so
// "not carried" and "empty" never collide. Optional/variant-shaped fields are
// JSON-encoded into a *_json string property by the projector (M3), not here.

// Value is a Neo4j-legal property value: a primitive (string/int/bool) or a
// homogeneous slice of primitives. The projector is responsible for only ever
// passing legal values; the writers render whatever is here.
type Value any

// Props is a property bag. A nil entry is dropped by prune().
type Props map[string]Value

// NodeRef is how an edge addresses an endpoint: the (label, keyProp, value) an
// edge MATCHes on. Label is the MERGE label (labels[0]) of the target node.
type NodeRef struct {
	Label   string
	KeyProp string
	Value   string
}

// NodeRow is one graph node. Labels[0] is the constrained MERGE label; the rest
// are SET as extra labels (e.g. the :GoCanNode marker, the specific kind label
// alongside the shared :GoSymbol). Module is in-memory ONLY — the owning
// module's id, used by the incremental writer's per-module diff; it is NEVER
// emitted as a graph property.
type NodeRow struct {
	Labels  []string
	KeyProp string
	Value   string
	Props   Props
	Module  string
}

// EdgeRow is one typed relationship. Key is the optional _k relationship
// discriminant: when set, the MERGE is on {_k: Key} so legitimately-parallel
// edges between the same endpoint pair (a conditional's true/false CFG pair,
// per-(var,prov) DDG edges) survive instead of collapsing.
type EdgeRow struct {
	Type  string
	From  NodeRef
	To    NodeRef
	Props Props
	Key   string
}

// GraphRows is the finished, deterministic bag.
type GraphRows struct {
	Nodes []NodeRow
	Edges []EdgeRow
}

// ─── RowBuilder ──────────────────────────────────────────────────────────────

// RowBuilder accumulates nodes and edges with in-memory MERGE semantics. Nodes
// dedup on canonical ID; exact edge facts dedup while preserving kind, site,
// key and properties. Edges whose target
// may be external/library code are DEFERRED and kept at finish() only if the
// target node was actually emitted — the edge-only-when-resolved rule, so an
// unresolved target degrades to a source-node property instead of a dangling edge.
type RowBuilder struct {
	nodeIndex map[string]int // canonical ID (label/value for non-can nodes) -> row
	nodes     []NodeRow
	edges     []EdgeRow
	deferred  []EdgeRow
	noEdges   bool // noEdges makes a node-only builder (pass 1).
}

// NewRowBuilder returns an empty builder.
func NewRowBuilder() *RowBuilder {
	return &RowBuilder{nodeIndex: make(map[string]int)}
}

// Node upserts a node keyed on canonical ID (label/value for non-can nodes). Re-seeing the same identity
// MERGES props (last-write-wins) and UNIONs labels — a hot external symbol
// collapses to one row. Returns a NodeRef edges can address it by. nil props
// are pruned on the way in.
func (b *RowBuilder) Node(labels []string, keyProp, value string, props Props, module string) NodeRef {
	if len(labels) == 0 {
		panic("neo4j: Node requires at least one label (labels[0] is the MERGE label)")
	}
	k := labels[0] + "\x00" + value
	if strings.HasPrefix(value, "can://") {
		k = value
	}
	if i, ok := b.nodeIndex[k]; ok {
		existing := &b.nodes[i]
		existing.Labels = unionLabels(existing.Labels, labels)
		for pk, pv := range prune(props) {
			if existing.Props == nil {
				existing.Props = Props{}
			}
			existing.Props[pk] = pv
		}
		if existing.Module == "" {
			existing.Module = module
		}
		return NodeRef{Label: labels[0], KeyProp: keyProp, Value: value}
	}
	b.nodeIndex[k] = len(b.nodes)
	b.nodes = append(b.nodes, NodeRow{
		Labels:  append([]string(nil), labels...),
		KeyProp: keyProp,
		Value:   value,
		Props:   prune(props),
		Module:  module,
	})
	return NodeRef{Label: labels[0], KeyProp: keyProp, Value: value}
}

// Edge appends a relationship whose endpoints are known to exist this run.
// Exact duplicate facts are collapsed at Finish.
func (b *RowBuilder) Edge(relType string, from, to NodeRef, props Props, key string) {
	if b.noEdges {
		return
	}
	b.edges = append(b.edges, EdgeRow{Type: relType, From: from, To: to, Props: prune(props), Key: key})
}

// EdgeToSymbol defers a relationship whose target (addressed by its can:// id)
// may be library/external code not present in the graph. At finish() the edge
// is kept ONLY if a node with that (label, value) was emitted — so EXTENDS/
// SATISFIES/RESOLVES_TO never dangle. targetLabel is the MERGE label the target
// would carry if present (e.g. SymbolLabel).
func (b *RowBuilder) EdgeToSymbol(relType string, from NodeRef, targetLabel, targetKey, targetValue string, props Props, key string) {
	if b.noEdges {
		return
	}
	b.deferred = append(b.deferred, EdgeRow{
		Type:  relType,
		From:  from,
		To:    NodeRef{Label: targetLabel, KeyProp: targetKey, Value: targetValue},
		Props: prune(props),
		Key:   key,
	})
}

// Finish resolves deferred edges against the nodes of this builder, then sorts.
func (b *RowBuilder) Finish() GraphRows {
	emitted := make(map[string]bool, len(b.nodes))
	for _, n := range b.nodes {
		for _, label := range n.Labels {
			emitted[label+"\x00"+n.Value] = true
		}
	}
	return b.finish(func(e EdgeRow) bool { return emitted[e.To.Label+"\x00"+e.To.Value] })
}

// finishWith resolves deferred edges against symbols, the ids of every :GoSymbol node.
// Every deferred edge targets SymbolLabel, so the id alone decides.
func (b *RowBuilder) finishWith(symbols map[string]bool) GraphRows {
	return b.finish(func(e EdgeRow) bool { return e.To.Label == SymbolLabel && symbols[e.To.Value] })
}

// finish keeps the deferred edges that pass keep, removes duplicates, and sorts
// nodes and edges by a stable key. Determinism matters: identical input must
// yield byte-identical output downstream.
func (b *RowBuilder) finish(keep func(EdgeRow) bool) GraphRows {
	for _, e := range b.deferred {
		if keep(e) {
			b.edges = append(b.edges, e)
		}
	}

	seenEdges := map[string]bool{}
	unique := b.edges[:0]
	for _, e := range b.edges {
		props, _ := json.Marshal(e.Props)
		key := e.Type + "\x00" + e.From.Value + "\x00" + e.To.Value + "\x00" + e.Key + "\x00" + string(props)
		if !seenEdges[key] {
			seenEdges[key] = true
			unique = append(unique, e)
		}
	}
	b.edges = unique
	sort.Slice(b.nodes, func(i, j int) bool {
		if b.nodes[i].Labels[0] != b.nodes[j].Labels[0] {
			return b.nodes[i].Labels[0] < b.nodes[j].Labels[0]
		}
		return b.nodes[i].Value < b.nodes[j].Value
	})
	sort.Slice(b.edges, func(i, j int) bool {
		return edgeSortKey(b.edges[i]) < edgeSortKey(b.edges[j])
	})

	return GraphRows{Nodes: b.nodes, Edges: b.edges}
}

// edgeSortKey is the total order for edges: type, then endpoints, then the _k
// discriminant (so parallel edges per pair order stably).
func edgeSortKey(e EdgeRow) string {
	props, _ := json.Marshal(e.Props)
	return strings.Join([]string{e.Type, e.From.Label, e.From.Value, e.To.Label, e.To.Value, e.Key, string(props)}, "\x00")
}

// ─── scoping helpers ──────────────────────────────────────────────────────────

// applicationPrefix returns the bare application id used to scope destructive
// statements. It REFUSES anything that is not a canonical can://<namespace>/<app> id (an
// empty or deeper id would silently widen or narrow the blast radius): it
// returns ("", false) so a hand-built GraphRows with no proper application root
// gets NO destructive statement. The app segment is the outermost, so one
// prefix spans every module the app owns and nothing another app owns.
func applicationPrefix(appID string) (string, bool) {
	const scheme = "can://"
	if !strings.HasPrefix(appID, scheme) {
		return "", false
	}
	rest := strings.TrimPrefix(appID, scheme)
	// A bare app id is exactly two non-empty encoded segments, no deeper.
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", false
	}
	return appID, true
}

// descendantPrefix appends "/" to a can:// id so a STARTS WITH predicate matches
// strict descendants only — "foo.go" is not treated as a prefix of "foo.go2",
// and the app root id itself (can://app) is outside its own descendant
// prefix (can://app/), so a wipe must match the root separately.
func descendantPrefix(canID string) string {
	return canID + "/"
}

// ─── pruning & Cypher-literal rendering ───────────────────────────────────────

// prune drops nil-valued and empty-slice properties: in Neo4j an absent
// property is null, so a non-fact must simply not be written. Returns nil for
// an all-empty bag so callers can leave Props nil.
func prune(p Props) Props {
	if len(p) == 0 {
		return nil
	}
	out := make(Props, len(p))
	for k, v := range p {
		if v == nil {
			continue
		}
		if s, ok := v.([]string); ok && len(s) == 0 {
			continue
		}
		out[k] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// cypherValue renders a Neo4j-legal value as a Cypher literal (used by the
// snapshot writer; the Bolt writer passes values as parameters instead).
func cypherValue(v Value) string {
	var b strings.Builder
	writeCypherValue(&b, v)
	return b.String()
}

// cypherString renders a Cypher single-quoted string literal with escaping.
func cypherString(s string) string {
	var b strings.Builder
	writeCypherString(&b, s)
	return b.String()
}

func cypherMap(p Props) string {
	var b strings.Builder
	writeCypherMap(&b, p)
	return b.String()
}

// writeCypherValue writes v as a Cypher literal to b. The snapshot writes
// values straight to its file this way, so a large artifact source is never
// copied into a string first (#80).
func writeCypherValue(b scriptWriter, v Value) {
	switch x := v.(type) {
	case nil:
		put(b, "null")
	case string:
		writeCypherString(b, x)
	case bool:
		if x {
			put(b, "true")
		} else {
			put(b, "false")
		}
	case int:
		put(b, strconv.Itoa(x))
	case int64:
		put(b, strconv.FormatInt(x, 10))
	case []string:
		put(b, "[")
		for i, s := range x {
			if i > 0 {
				put(b, ", ")
			}
			writeCypherString(b, s)
		}
		put(b, "]")
	default:
		// Fall back to a quoted Go rendering rather than emit something illegal.
		writeCypherString(b, fmt.Sprintf("%v", x))
	}
}

// writeCypherString writes s as a Cypher single-quoted string literal: ', \\,
// newline, carriage return and tab escaped, each invalid UTF-8 byte written as
// U+FFFD. Runs of plain text are written as they are.
func writeCypherString(b scriptWriter, s string) {
	put(b, "'")
	start := 0
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		var esc string
		switch {
		case r == '\'':
			esc = `\'`
		case r == '\\':
			esc = `\\`
		case r == '\n':
			esc = `\n`
		case r == '\r':
			esc = `\r`
		case r == '\t':
			esc = `\t`
		case r == utf8.RuneError && size == 1:
			esc = string(utf8.RuneError)
		default:
			i += size
			continue
		}
		put(b, s[start:i])
		put(b, esc)
		i += size
		start = i
	}
	put(b, s[start:])
	put(b, "'")
}

// writeCypherMap writes p as a Cypher map literal, keys sorted.
func writeCypherMap(b scriptWriter, p Props) {
	if len(p) == 0 {
		put(b, "{}")
		return
	}
	keys := make([]string, 0, len(p))
	for k := range p {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	put(b, "{")
	for i, k := range keys {
		if i > 0 {
			put(b, ", ")
		}
		put(b, k+": ")
		writeCypherValue(b, p[k])
	}
	put(b, "}")
}

// unionLabels merges two label slices preserving order and de-duplicating,
// keeping labels[0] (the MERGE label) first.
func unionLabels(a, b []string) []string {
	seen := make(map[string]bool, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, l := range a {
		if !seen[l] {
			seen[l] = true
			out = append(out, l)
		}
	}
	for _, l := range b {
		if !seen[l] {
			seen[l] = true
			out = append(out, l)
		}
	}
	return out
}

// edgeFactID retains distinct site/context/evidence facts through relationship
// MERGE. Endpoints, type and original Key remain separate identity components.
// JSON orders map keys, so equivalent property bags produce the same digest.
func edgeFactID(e EdgeRow) string {
	data, _ := json.Marshal(prune(e.Props))
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

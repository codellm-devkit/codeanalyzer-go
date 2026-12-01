package neo4j

import (
	"context"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/codellm-devkit/codeanalyzer-go/internal/schema"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// recordingSession is a DB-free SessionWithContext: it records which path a
// statement takes (implicit Run vs an explicit ExecuteWrite transaction).
// Methods it does not override panic through the nil embedded interface.
type recordingSession struct {
	neo4j.SessionWithContext
	autoCommit []string
	explicit   int
}

func (s *recordingSession) Run(_ context.Context, q string, _ map[string]any, _ ...func(*neo4j.TransactionConfig)) (neo4j.ResultWithContext, error) {
	s.autoCommit = append(s.autoCommit, q)
	return consumedResult{}, nil
}

func (s *recordingSession) ExecuteWrite(context.Context, neo4j.ManagedTransactionWork, ...func(*neo4j.TransactionConfig)) (any, error) {
	s.explicit++
	return nil, nil
}

type consumedResult struct{ neo4j.ResultWithContext }

func (consumedResult) Consume(context.Context) (neo4j.ResultSummary, error) { return nil, nil }

// TestEagerPurge_RunsAsImplicitTransaction: Neo4j 5 rejects CALL { … } IN
// TRANSACTIONS inside an explicit transaction (what ExecuteWrite opens), so
// the batched eager purge must go through the session's implicit Run path.
func TestEagerPurge_RunsAsImplicitTransaction(t *testing.T) {
	if q, _ := eagerPurgeQuery("can://app/app"); !strings.Contains(q, "IN TRANSACTIONS") {
		t.Fatalf("eagerPurgeQuery is not batched: %q", q)
	}
	s := &recordingSession{}
	w := &boltWriter{ctx: context.Background(), session: s}
	if err := w.eagerPurge("can://app/app"); err != nil {
		t.Fatal(err)
	}
	if s.explicit != 0 {
		t.Errorf("eagerPurge opened %d explicit transaction(s)", s.explicit)
	}
	if len(s.autoCommit) != 1 || !strings.Contains(s.autoCommit[0], "IN TRANSACTIONS") {
		t.Errorf("eagerPurge auto-commit statements = %q, want the one batched purge", s.autoCommit)
	}
}

// TestEagerPurge_OnlyOnFullRun: the app-wide purge deletes every node under the
// app prefix, so it must not run when --target-files limited the analysis to a
// few packages. Otherwise `--eager -t file.go` would wipe the app and push back
// only the targeted part.
func TestEagerPurge_OnlyOnFullRun(t *testing.T) {
	cases := []struct {
		eager, fullRun, scoped, want bool
	}{
		{eager: true, fullRun: true, scoped: true, want: true},
		{eager: true, fullRun: false, scoped: true, want: false},
		{eager: false, fullRun: true, scoped: true, want: false},
		{eager: true, fullRun: true, scoped: false, want: false},
	}
	for _, c := range cases {
		w := &boltWriter{cfg: BoltConfig{Eager: c.eager, FullRun: c.fullRun}}
		if got := w.shouldEagerPurge(c.scoped); got != c.want {
			t.Errorf("eager=%v fullRun=%v scoped=%v: shouldEagerPurge = %v, want %v",
				c.eager, c.fullRun, c.scoped, got, c.want)
		}
	}
}

// fakeDB is a DB-free SessionWithContext for the push algorithm: reads
// answer the stored-application gate with SchemaVersion and level (when
// non-zero; else no stored level) and the content_hash diff with
// hashes[module id] (an unchanged module when it equals the local hash);
// every write statement is recorded with its parameters.
type fakeDB struct {
	neo4j.SessionWithContext
	hashes map[string]string
	level  int64
	// rawLevel, when non-nil, is the stored max_level returned verbatim
	// (any type), overriding level.
	missingIdentity  bool
	missingAnchor    bool
	missingName      bool
	missingNamespace bool
	rawIdentity      any
	rawName          any
	rawNamespace     any
	rawLevel         any
	writes           []fakeStmt
	txs              int // ExecuteWrite calls (explicit write transactions)
}

type fakeStmt struct {
	q      string
	params map[string]any
}

type fakeTx struct {
	neo4j.ManagedTransaction
	db *fakeDB
}

func (s *fakeDB) Run(_ context.Context, q string, params map[string]any, _ ...func(*neo4j.TransactionConfig)) (neo4j.ResultWithContext, error) {
	s.writes = append(s.writes, fakeStmt{q, params})
	return consumedResult{}, nil
}

func (s *fakeDB) ExecuteWrite(ctx context.Context, work neo4j.ManagedTransactionWork, _ ...func(*neo4j.TransactionConfig)) (any, error) {
	s.txs++
	return work(fakeTx{db: s})
}

func (s *fakeDB) ExecuteRead(ctx context.Context, work neo4j.ManagedTransactionWork, _ ...func(*neo4j.TransactionConfig)) (any, error) {
	return work(fakeTx{db: s})
}

func (tx fakeTx) Run(_ context.Context, q string, params map[string]any) (neo4j.ResultWithContext, error) {
	switch {
	case strings.Contains(q, "a.schema_version"):
		if tx.db.missingAnchor {
			return &fakeResult{}, nil
		}
		var lvl any
		if tx.db.level != 0 {
			lvl = tx.db.level
		}
		if tx.db.rawLevel != nil {
			lvl = tx.db.rawLevel
		}
		identity := any(int64(2))
		if tx.db.missingIdentity {
			identity = nil
		}
		if tx.db.rawIdentity != nil {
			identity = tx.db.rawIdentity
		}
		parts := strings.Split(strings.TrimPrefix(params["id"].(string), "can://"), "/")
		ns, _ := url.PathUnescape(parts[0])
		name, _ := url.PathUnescape(parts[1])
		var rawName any = name
		var rawNamespace any = ns
		if tx.db.missingName {
			rawName = nil
		}
		if tx.db.missingNamespace {
			rawNamespace = nil
		}
		if tx.db.rawName != nil {
			rawName = tx.db.rawName
		}
		if tx.db.rawNamespace != nil {
			rawNamespace = tx.db.rawNamespace
		}
		return &fakeResult{rec: &neo4j.Record{Keys: []string{"v", "l", "iv", "an", "ns"}, Values: []any{SchemaVersion, lvl, identity, rawName, rawNamespace}}}, nil
	case strings.Contains(q, "RETURN m.content_hash"):
		h, ok := tx.db.hashes[params["id"].(string)]
		if !ok {
			return &fakeResult{}, nil
		}
		return &fakeResult{rec: &neo4j.Record{Keys: []string{"h"}, Values: []any{h}}}, nil
	}
	tx.db.writes = append(tx.db.writes, fakeStmt{q, params})
	return &fakeResult{}, nil
}

type fakeResult struct {
	neo4j.ResultWithContext
	rec  *neo4j.Record
	done bool
}

func (r *fakeResult) Next(context.Context) bool {
	if r.rec == nil || r.done {
		return false
	}
	r.done = true
	return true
}
func (r *fakeResult) Record() *neo4j.Record { return r.rec }
func (r *fakeResult) Err() error            { return nil }

// pushedIDs returns the node keys (row.k of node MERGEs) and the edge
// (type, a, b) triples a push wrote.
func (s *fakeDB) pushed() (nodes map[string]bool, edges map[string]int) {
	nodes, edges = map[string]bool{}, map[string]int{}
	for _, st := range s.writes {
		rows, _ := st.params["rows"].([]map[string]any)
		switch {
		case strings.Contains(st.q, "MERGE (n:"):
			for _, r := range rows {
				nodes[r["k"].(string)] = true
			}
		case strings.Contains(st.q, "MERGE (a)-[r:"):
			typ := st.q[strings.Index(st.q, "[r:")+3:]
			typ = typ[:strings.IndexAny(typ, " ]")]
			edges[typ] += len(rows)
		}
	}
	return nodes, edges
}

// pushRows replays rows through a fresh writer on db.
func pushRows(t *testing.T, db *fakeDB, rows GraphRows, appID string, cfg BoltConfig) {
	t.Helper()
	if _, _, err := replayRows(rows, newBoltWriter(context.Background(), db, appID, cfg)); err != nil {
		t.Fatal(err)
	}
}

// pushPaths runs body once, in a "replay" subtest, with a replay of
// Project(a) and once, in a "stream" subtest, with a streamGraph push of a's
// tree.
func pushPaths(t *testing.T, a *schema.Analysis, body func(t *testing.T, push func(*fakeDB, BoltConfig))) {
	t.Helper()
	rows := Project(a)
	t.Run("replay", func(t *testing.T) {
		body(t, func(db *fakeDB, cfg BoltConfig) { pushRows(t, db, rows, a.Application.ID, cfg) })
	})
	t.Run("stream", func(t *testing.T) {
		body(t, func(db *fakeDB, cfg BoltConfig) {
			t.Helper()
			if _, _, err := streamGraph(treeSource(a), newBoltWriter(context.Background(), db, a.Application.ID, cfg)); err != nil {
				t.Fatal(err)
			}
		})
	})
}

// TestBolt_LazyPushUpsertsL4RowsOfUnchangedModules (D5): on a lazy push
// where every module's content_hash matches the DB, the L1–L3 nodes of the
// (unchanged) modules are skipped, but every L4 row is upserted — each param
// vertex of a callable, each stand-in body node, and every GO_PARAM_IN /
// GO_PARAM_OUT / GO_SUMMARY row and port GO_DDG row (prov ≠ ssa). On an
// eager push nothing is skipped.
func TestBolt_LazyPushUpsertsL4RowsOfUnchangedModules(t *testing.T) {
	a := buildDataflowL4(t)
	rows := Project(a)
	byModule, _, _ := partitionNodes(rows.Nodes)
	hashes := map[string]string{}
	for m, ns := range byModule {
		hashes[m] = moduleHash(ns)
		if hashes[m] == "" {
			t.Fatalf("module %s has no content_hash", m)
		}
	}
	pushPaths(t, a, func(t *testing.T, push func(*fakeDB, BoltConfig)) {
		db := &fakeDB{hashes: hashes}
		push(db, BoltConfig{})
		nodes, edges := db.pushed()

		var vertices, l3Skipped int
		for _, n := range rows.Nodes {
			if n.Labels[0] != LabelBodyNode {
				continue
			}
			kind, _ := n.Props["kind"].(string)
			switch {
			case isVertex(kind):
				vertices++
				if !nodes[n.Value] {
					t.Errorf("L4 vertex %s of an unchanged module not upserted", n.Value)
				}
			case n.Module != "":
				if nodes[n.Value] {
					t.Errorf("L3 body node %s of an unchanged module upserted on a lazy push", n.Value)
				}
				l3Skipped++
			}
		}
		if vertices == 0 || l3Skipped == 0 {
			t.Fatalf("fixture: %d vertices, %d L3 body nodes", vertices, l3Skipped)
		}
		standIns := 0
		for _, ext := range a.Application.ExternalSymbols {
			for _, n := range ext.Body {
				standIns++
				if !nodes[n.ID] {
					t.Errorf("stand-in vertex %s not upserted", n.ID)
				}
			}
		}
		if standIns == 0 {
			t.Fatal("fixture has no stand-in body")
		}
		portRows := 0
		for _, e := range rows.Edges {
			if p, _ := e.Props["prov"].([]string); e.Type == RelDDG && strings.Join(p, ",") != "ssa" {
				portRows++
			}
		}
		for _, rel := range []string{RelParamIn, RelParamOut, RelSummary, RelDDG} {
			if want := countEdges(rows, rel); want == 0 || edges[rel] != want {
				t.Errorf("%s: pushed %d rows, projected %d", rel, edges[rel], want)
			}
		}
		if portRows == 0 {
			t.Error("fixture has no port GO_DDG row")
		}

		// Eager: every node of every module is upserted.
		db = &fakeDB{hashes: hashes}
		push(db, BoltConfig{Eager: true, FullRun: true})
		nodes, _ = db.pushed()
		for _, n := range rows.Nodes {
			if !nodes[n.Value] {
				t.Fatalf("eager push skipped %s", n.Value)
			}
		}
	})
}

// TestBolt_LazyPushForcesFullOnLowerStoredLevel: a graph first pushed at a
// lower level (an L3 push) has no L4 rows, and a lazy L4 push must not skip
// an unchanged module's L3 nodes: they may be missing L4 vertices' parents,
// and an edge MATCH on a missing endpoint drops the row silently. A stored
// max_level below the current one forces every module's upsert; an equal
// (or higher) stored level keeps the content_hash diff.
func TestBolt_LazyPushForcesFullOnLowerStoredLevel(t *testing.T) {
	a := buildDataflowL4(t)
	if a.MaxLevel != 4 {
		t.Fatalf("fixture max_level = %d, want 4", a.MaxLevel)
	}
	rows := Project(a)
	byModule, _, _ := partitionNodes(rows.Nodes)
	hashes := map[string]string{}
	for m, ns := range byModule {
		hashes[m] = moduleHash(ns)
	}
	pushPaths(t, a, func(t *testing.T, pushWith func(*fakeDB, BoltConfig)) {
		push := func(stored int64) map[string]bool {
			db := &fakeDB{hashes: hashes, level: stored}
			pushWith(db, BoltConfig{})
			nodes, _ := db.pushed()
			return nodes
		}
		moduleNodes := 0
		for _, ns := range byModule {
			moduleNodes += len(ns)
		}
		if moduleNodes == 0 {
			t.Fatal("fixture has no module-owned nodes")
		}
		for _, stored := range []int64{1, 3} {
			nodes := push(stored)
			for m, ns := range byModule {
				for _, n := range ns {
					if !nodes[n.Value] {
						t.Fatalf("stored level %d: module %s node %s not upserted", stored, m, n.Value)
					}
				}
			}
		}
		for _, stored := range []int64{4, 5} {
			nodes := push(stored)
			for _, ns := range byModule {
				for _, n := range ns {
					if nodes[n.Value] {
						t.Fatalf("stored level %d: unchanged module node %s upserted", stored, n.Value)
					}
				}
			}
		}
	})
}

// TestBolt_LazyPushForcesFullOnUnreadableStoredLevel: a stored max_level
// that is present but not an integer (a float, a string — a graph written by
// another tool, or hand-edited) cannot be compared with this push's level,
// so the lazy push fails safe and upserts every module, as for a lower one.
func TestBolt_LazyPushForcesFullOnUnreadableStoredLevel(t *testing.T) {
	a := buildDataflowL4(t)
	rows := Project(a)
	byModule, _, _ := partitionNodes(rows.Nodes)
	hashes := map[string]string{}
	for m, ns := range byModule {
		hashes[m] = moduleHash(ns)
	}
	pushPaths(t, a, func(t *testing.T, push func(*fakeDB, BoltConfig)) {
		for _, raw := range []any{float64(4), "4", true} {
			db := &fakeDB{hashes: hashes, rawLevel: raw}
			push(db, BoltConfig{})
			nodes, _ := db.pushed()
			for m, ns := range byModule {
				for _, n := range ns {
					if !nodes[n.Value] {
						t.Fatalf("stored max_level %T(%v): module %s node %s not upserted", raw, raw, m, n.Value)
					}
				}
			}
		}
	})
}

// TestBolt_CleanPushClearsDegradedJSON (F6): the projector prunes a nil
// degraded_json, and `SET n += row.p` keeps a property row.p lacks, so a
// clean push over a graph an earlier degraded run wrote would leave the
// stale degraded_json behind (and the SDK would refuse "no flow"
// certificates). The application row therefore carries an explicit null
// when nothing is degraded, which SET += removes; a degraded run keeps its
// JSON string.
func TestBolt_CleanPushClearsDegradedJSON(t *testing.T) {
	a := buildDataflowL4(t)
	if len(a.Degraded) != 0 {
		t.Fatalf("fixture degraded: %+v", a.Degraded)
	}
	appPropsOf := func(t *testing.T, db *fakeDB) map[string]any {
		t.Helper()
		for _, st := range db.writes {
			if !strings.Contains(st.q, "MERGE (n:"+LabelApplication+" ") {
				continue
			}
			for _, r := range st.params["rows"].([]map[string]any) {
				if r["k"] == a.Application.ID {
					return r["p"].(map[string]any)
				}
			}
		}
		t.Fatal("no :GoApplication upsert")
		return nil
	}
	appProps := func(rows GraphRows) map[string]any {
		t.Helper()
		db := &fakeDB{level: 4}
		pushRows(t, db, rows, a.Application.ID, BoltConfig{})
		return appPropsOf(t, db)
	}
	clean := func(t *testing.T, p map[string]any) {
		t.Helper()
		if v, has := p["degraded_json"]; !has || v != nil {
			t.Errorf("clean push: degraded_json = %v (present %v), want an explicit null", v, has)
		}
	}
	clean(t, appProps(Project(a)))
	t.Run("stream", func(t *testing.T) {
		db := &fakeDB{level: 4}
		if _, _, err := streamGraph(treeSource(a), newBoltWriter(context.Background(), db, a.Application.ID, BoltConfig{})); err != nil {
			t.Fatal(err)
		}
		clean(t, appPropsOf(t, db))
	})
	rows := Project(a)
	for i, n := range rows.Nodes {
		if n.Labels[0] == LabelApplication {
			rows.Nodes[i].Props = Props{"degraded_json": `[{"code":"no_vta"}]`, "max_level": int64(4)}
		}
	}
	if v := appProps(rows)["degraded_json"]; v != `[{"code":"no_vta"}]` {
		t.Errorf("degraded push: degraded_json = %v, want the JSON string", v)
	}
}

func TestIncompatibleIdentityReadOnly(t *testing.T) {
	for _, iv := range []any{int64(1), "2", float64(2), true} {
		db := &fakeDB{rawIdentity: iv}
		w := newBoltWriter(context.Background(), db, "can://team/app", BoltConfig{})
		if err := w.begin(NodeRow{}); err == nil {
			t.Errorf("accepted %v", iv)
		}
		if len(db.writes) != 0 {
			t.Fatal("wrote before identity gate")
		}
	}
}

func TestMissingStoredIdentityReadOnly(t *testing.T) {
	db := &fakeDB{missingIdentity: true}
	w := newBoltWriter(context.Background(), db, "can://team/app", BoltConfig{})
	if err := w.begin(NodeRow{}); err == nil {
		t.Fatal("accepted legacy anchor")
	}
	if len(db.writes) != 0 {
		t.Fatal("wrote before rejecting legacy anchor")
	}
}

func TestWritersPreserveDistinctEdgeFacts(t *testing.T) {
	for _, key := range []string{"", "original-key"} {
		for _, field := range []string{"site", "context"} {
			t.Run(key+"/"+field, func(t *testing.T) {
				build := func(reverse bool) GraphRows {
					b := NewRowBuilder()
					n := b.Node([]string{LabelCallable}, "id", "can://team/app/go/a", nil, "")
					sites := []string{"one", "two"}
					if reverse {
						sites[0], sites[1] = sites[1], sites[0]
					}
					for _, site := range sites {
						props := Props{"site": "shared", "context": "shared"}
						props[field] = site
						b.Edge(RelCalls, n, n, props, key)
					}
					return b.Finish()
				}
				var scripts []string
				var batches [][]map[string]any
				for _, reverse := range []bool{false, true} {
					rows := build(reverse)
					var script strings.Builder
					writeEdgeBatches(&script, rows.Edges)
					scripts = append(scripts, script.String())
					db := &fakeDB{}
					w := &boltWriter{ctx: context.Background(), session: db}
					if err := w.upsertEdges(rows.Edges); err != nil {
						t.Fatal(err)
					}
					if len(db.writes) != 1 {
						t.Fatalf("writes %d", len(db.writes))
					}
					q := db.writes[0].q
					if !strings.Contains(q, "_fact: row.f") || !strings.Contains(script.String(), "_fact: row.f") {
						t.Fatalf("fact identity missing:\n%s\n%s", q, script.String())
					}
					batch := db.writes[0].params["rows"].([]map[string]any)
					batches = append(batches, batch)
					if len(batch) != 2 || batch[0]["f"] == nil || batch[0]["f"] == batch[1]["f"] {
						t.Fatalf("collapsed facts: %+v", batch)
					}
					for _, row := range batch {
						f, ok := row["f"].(string)
						if !ok || !strings.Contains(script.String(), "f: "+cypherString(f)) {
							t.Fatalf("writer identity differs: %+v", row)
						}
						if key != "" {
							if row["k"] != key || !strings.Contains(q, "_k: row.k") || !strings.Contains(script.String(), "k: "+cypherString(key)) {
								t.Fatal("original key lost")
							}
						} else if _, ok := row["k"]; ok {
							t.Fatal("invented original key")
						}
					}
				}
				if scripts[0] != scripts[1] || !reflect.DeepEqual(batches[0], batches[1]) {
					t.Fatal("input order changes writer identities")
				}
			})
		}
	}
}

func TestStoredOwnerMismatchReadOnly(t *testing.T) {
	for _, db := range []*fakeDB{{missingName: true}, {missingNamespace: true}, {rawName: "other"}, {rawNamespace: "other"}, {rawName: 42}, {rawNamespace: 42}} {
		w := newBoltWriter(context.Background(), db, "can://team/app", BoltConfig{})
		if err := w.begin(NodeRow{}); err == nil {
			t.Fatal("accepted contradictory stored owner")
		}
		if len(db.writes) != 0 {
			t.Fatal("wrote before rejecting stored owner")
		}
	}
}

func TestStoredOwnerAllowsFreshAndMatchingAnchor(t *testing.T) {
	for _, db := range []*fakeDB{{missingAnchor: true}, {}} {
		w := newBoltWriter(context.Background(), db, "can://team/app", BoltConfig{})
		if _, err := w.storedAppStale(); err != nil {
			t.Fatal(err)
		}
		if len(db.writes) != 0 {
			t.Fatal("identity probe mutated graph")
		}
	}
}

// TestBolt_UpsertsAreBatched (#59): a node or edge group larger than one batch
// must be split over several write transactions of at most boltBatchSize rows.
// One UNWIND of a whole group (millions of L4 rows on a large app) exceeds
// Neo4j's dbms.memory.transaction.total.max and the client's memory.
func TestBolt_UpsertsAreBatched(t *testing.T) {
	const n = 2*boltBatchSize + 1
	nodes := make([]NodeRow, n)
	edges := make([]EdgeRow, n)
	for i := range nodes {
		id := fmt.Sprintf("can://team/app/go/f.go/fn%d", i)
		nodes[i] = NodeRow{Labels: []string{LabelCallable, SymbolLabel, MarkerLabel}, KeyProp: "id", Value: id, Props: Props{"name": id}}
		ref := NodeRef{Label: LabelCallable, KeyProp: "id", Value: id}
		edges[i] = EdgeRow{Type: RelCalls, From: ref, To: ref, Props: Props{"weight": 1}}
	}
	db := &fakeDB{}
	w := &boltWriter{ctx: context.Background(), session: db}
	if err := w.upsertNodes(nodes); err != nil {
		t.Fatal(err)
	}
	if err := w.upsertEdges(edges); err != nil {
		t.Fatal(err)
	}
	for _, st := range db.writes {
		if rows, _ := st.params["rows"].([]map[string]any); len(rows) > boltBatchSize {
			t.Errorf("one statement carries %d rows, want at most %d", len(rows), boltBatchSize)
		}
	}
	if want := 2 * 3; db.txs != want || len(db.writes) != want {
		t.Errorf("%d transactions, %d statements; want %d of each (3 node + 3 edge batches)", db.txs, len(db.writes), want)
	}
	gotNodes, gotEdges := db.pushed()
	if len(gotNodes) != n || gotEdges[RelCalls] != n {
		t.Errorf("pushed %d nodes, %d edges; want %d of each", len(gotNodes), gotEdges[RelCalls], n)
	}
}

// TestBolt_StreamPushOrder (spec §6): no edge statement runs before the last
// node statement, on an eager and on a lazy push, and an eager push purges
// each module before it writes that module's nodes.
func TestBolt_StreamPushOrder(t *testing.T) {
	a := buildDataflowL4(t)
	t.Run("eager", func(t *testing.T) { streamPushOrder(t, a, BoltConfig{Eager: true, FullRun: true}) })
	t.Run("lazy", func(t *testing.T) { streamPushOrder(t, a, BoltConfig{}) })
}

func streamPushOrder(t *testing.T, a *schema.Analysis, cfg BoltConfig) {
	db := &fakeDB{}
	w := newBoltWriter(context.Background(), db, a.Application.ID, cfg)
	if _, _, err := streamGraph(treeSource(a), w); err != nil {
		t.Fatal(err)
	}
	lastNode, firstEdge := -1, len(db.writes)
	purgedAt := map[string]int{}   // module id -> statement index of its purge
	firstWrite := map[string]int{} // node id -> statement index of its first MERGE
	for i, st := range db.writes {
		switch {
		case strings.Contains(st.q, "MERGE (n:"):
			lastNode = i
			for _, r := range st.params["rows"].([]map[string]any) {
				if _, seen := firstWrite[r["k"].(string)]; !seen {
					firstWrite[r["k"].(string)] = i
				}
			}
		case strings.Contains(st.q, "MERGE (a)-[r:"):
			firstEdge = min(firstEdge, i)
		case strings.Contains(st.q, "DETACH DELETE n") && st.params["m"] != nil:
			purgedAt[st.params["m"].(string)] = i
		}
	}
	if lastNode < 0 || firstEdge == len(db.writes) {
		t.Fatalf("no node (%d) or no edge (%d) statement", lastNode, firstEdge)
	}
	if lastNode > firstEdge {
		t.Errorf("node statement %d runs after edge statement %d", lastNode, firstEdge)
	}
	if !cfg.Eager {
		if len(purgedAt) != 0 {
			t.Errorf("lazy push purged %d modules", len(purgedAt))
		}
		return
	}
	if len(purgedAt) != len(a.Application.SymbolTable) {
		t.Errorf("%d module purges, want %d", len(purgedAt), len(a.Application.SymbolTable))
	}
	for id, at := range firstWrite {
		for m, p := range purgedAt {
			if (id == m || strings.HasPrefix(id, m+"/")) && at < p {
				t.Errorf("node %s written at %d, before the purge of %s at %d", id, at, m, p)
			}
		}
	}
}

// TestBolt_ContentHashStampedAfterAllNodes (#59): a :GoModule row is written
// without its content_hash, and every hash is stamped only after the last
// node-upsert statement. Otherwise a push that dies between a :GoModule batch
// and the rest of that module's nodes would leave a matching hash, and the
// next lazy push would skip the module and drop the edges into its missing
// nodes. After the push every upserted module carries its hash.
func TestBolt_ContentHashStampedAfterAllNodes(t *testing.T) {
	a := buildDataflowL4(t)
	byModule, _, _ := partitionNodes(Project(a).Nodes)
	want := map[string]string{}
	for m, ns := range byModule {
		if want[m] = moduleHash(ns); want[m] == "" {
			t.Fatalf("module %s has no content_hash", m)
		}
	}
	pushPaths(t, a, func(t *testing.T, push func(*fakeDB, BoltConfig)) {
		for _, cfg := range []BoltConfig{{}, {Eager: true, FullRun: true}} {
			db := &fakeDB{}
			push(db, cfg)
			lastNode, firstStamp := -1, -1
			got := map[string]string{}
			for i, st := range db.writes {
				rows, _ := st.params["rows"].([]map[string]any)
				switch {
				case strings.Contains(st.q, "MERGE (n:"):
					lastNode = i
					for _, r := range rows {
						if h, has := r["p"].(map[string]any)["content_hash"]; has && h != nil {
							t.Errorf("eager=%v: node %v upserted with content_hash %v", cfg.Eager, r["k"], h)
						}
					}
				case strings.Contains(st.q, "content_hash"):
					if firstStamp < 0 {
						firstStamp = i
					}
					for _, r := range rows {
						got[r["id"].(string)] = r["h"].(string)
					}
				}
			}
			if firstStamp < 0 || firstStamp < lastNode {
				t.Errorf("eager=%v: first content_hash statement %d, last node statement %d", cfg.Eager, firstStamp, lastNode)
			}
			if fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("eager=%v: stamped %v, want %v", cfg.Eager, got, want)
			}
		}
		// A lazy push whose modules are all unchanged stamps nothing.
		db := &fakeDB{hashes: want, level: 4}
		push(db, BoltConfig{})
		for _, st := range db.writes {
			if strings.Contains(st.q, "content_hash") {
				t.Errorf("unchanged modules: content_hash statement %q", st.q)
			}
		}
	})
}

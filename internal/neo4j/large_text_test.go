package neo4j

import (
	"bufio"
	"bytes"
	"context"
	"runtime"
	"strings"
	"testing"

	"github.com/codellm-devkit/codeanalyzer-go/internal/schema"
)

// TestCypherValueWriters_MatchStrings: the streaming value writers write the
// same text as cypherValue and cypherMap, so the snapshot does not change.
func TestCypherValueWriters_MatchStrings(t *testing.T) {
	props := Props{
		"s": "it's \\ a\nb\r\tc ünï 🙂", "b": true, "f": false, "i": 3, "n": int64(-7),
		"l": []string{"x'y", "z"}, "e": []string{}, "nil": nil, "o": struct{ A int }{1},
	}
	var b strings.Builder
	writeCypherMap(&b, props)
	if got, want := b.String(), cypherMap(props); got != want {
		t.Errorf("writeCypherMap = %s\nwant            %s", got, want)
	}
	for k, v := range props {
		b.Reset()
		writeCypherValue(&b, v)
		if got, want := b.String(), cypherValue(v); got != want {
			t.Errorf("%s: writeCypherValue = %s, want %s", k, got, want)
		}
	}
}

func largeTextAnalysis(t *testing.T, sources ...string) *schema.Analysis {
	t.Helper()
	a := buildMultipackageL2(t)
	app := a.Application.ID
	a.Application.Artifacts = map[string]schema.Artifact{}
	for i, src := range sources {
		p := string(rune('a'+i)) + ".csv"
		a.Application.Artifacts[p] = schema.Artifact{ID: app + "/artifact/" + p, Kind: "artifact", Path: p,
			Format: "text", SizeBytes: int64(len(src)), Source: src, Extraction: "full"}
	}
	return a
}

// TestWriteCypher_LargeSourceIsStreamed (#80): the snapshot writes a large
// artifact source without building escaped copies of it.
func TestWriteCypher_LargeSourceIsStreamed(t *testing.T) {
	const size = 64 << 20
	a := largeTextAnalysis(t, strings.Repeat("abc,'def'\n", size/10))
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	var out bytes.Buffer
	out.Grow(size + size/2) // the output itself is not what this test measures
	runtime.ReadMemStats(&before)
	bw := bufio.NewWriterSize(&out, 64<<10)
	if _, _, err := streamGraph(treeSource(a), newCypherWriter(bw, a.Application.ID)); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if got := after.TotalAlloc - before.TotalAlloc; got > size/4 {
		t.Errorf("the snapshot allocated %d MB for a %d MB source; want under %d MB (streamed)", got>>20, size>>20, size/4>>20)
	}
}

// TestBolt_NodeBatchesAreLimitedBySize (#80): a node batch is flushed when its
// rows' text reaches boltBatchBytes, so large sources do not go to the server
// in one transaction. A single row larger than the limit goes alone.
func TestBolt_NodeBatchesAreLimitedBySize(t *testing.T) {
	big := strings.Repeat("x", boltBatchBytes/3)
	huge := strings.Repeat("y", boltBatchBytes*2)
	a := largeTextAnalysis(t, big, big, big, big, big, huge)
	db := &fakeDB{}
	if _, _, err := streamGraph(treeSource(a), newBoltWriter(context.Background(), db, a.Application.ID, BoltConfig{})); err != nil {
		t.Fatal(err)
	}
	artifactRows := 0
	for _, st := range db.writes {
		if !strings.Contains(st.q, "MERGE (n:"+LabelArtifact) {
			continue
		}
		rows, _ := st.params["rows"].([]map[string]any)
		artifactRows += len(rows)
		total := 0
		for _, r := range rows {
			if s, ok := r["p"].(map[string]any)["source"].(string); ok {
				total += len(s)
			}
		}
		if len(rows) > 1 && total > boltBatchBytes {
			t.Errorf("one batch carries %d rows with %d bytes of text; want at most %d", len(rows), total, boltBatchBytes)
		}
	}
	if artifactRows != 6 {
		t.Errorf("%d artifact rows pushed, want 6", artifactRows)
	}
}

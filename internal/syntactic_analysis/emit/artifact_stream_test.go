package emit

import (
	"bytes"
	"encoding/json"
	"math/rand/v2"
	"runtime"
	"strings"
	"testing"

	"github.com/codellm-devkit/codeanalyzer-go/internal/schema"
)

// TestWriteJSONString_EqualsMarshal: the streaming string writer writes the
// bytes json.Marshal writes for the same string: HTML escaping, \b \f \n \r
// \t, other control bytes as \u00XX, U+2028 / U+2029, and invalid UTF-8 as
// U+FFFD in whichever form this Go's encoding/json writes it.
func TestWriteJSONString_EqualsMarshal(t *testing.T) {
	cases := []string{
		"", "plain", `quote " and backslash \`, "<script>&amp;</script>",
		"\b\f\n\r\t\x00\x01\x1f\x7f", "line\u2028para\u2029end", "émoji 🙂 日本",
		"bad \xff utf8 \xc3", "trail \xe2\x80",
	}
	r := rand.New(rand.NewPCG(1, 2))
	for range 2000 {
		b := make([]byte, r.IntN(64))
		for i := range b {
			b[i] = byte(r.IntN(256))
		}
		cases = append(cases, string(b))
	}
	for _, s := range cases {
		want, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		var got bytes.Buffer
		if err := writeJSONString(&got, s); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got.Bytes(), want) {
			t.Fatalf("writeJSONString(%q) = %s, want %s", s, got.Bytes(), want)
		}
	}
}

func artifactTree(sources map[string]string) *schema.Analysis {
	arts := map[string]schema.Artifact{}
	for p, src := range sources {
		ext := "none"
		if src != "" {
			ext = "full"
		}
		arts[p] = schema.Artifact{ID: "can://a/a/artifact/" + p, Kind: "artifact", Path: p, Format: "text",
			SizeBytes: int64(len(src)), SHA256: "x", Source: src, Extraction: ext}
	}
	return &schema.Analysis{IdentityVersion: 2, SchemaVersion: schema.SchemaVersion, Language: schema.Language, MaxLevel: 1,
		Application: schema.Application{IdentityVersion: 2, ID: "can://a/a", Kind: "application",
			SymbolTable: map[string]schema.Module{}, Artifacts: arts,
			Dependencies: []schema.Dependency{{Name: "example.com/x", Ecosystem: "golang", Kind: "runtime", Prov: []string{"declared"}}}}}
}

// TestEncode_ArtifactsByteIdenticalToMarshal (#80): with the artifacts written
// one at a time and each source streamed, Encode still equals json.Marshal.
func TestEncode_ArtifactsByteIdenticalToMarshal(t *testing.T) {
	tree := artifactTree(map[string]string{
		"b.yaml": "port: 8080\n<&>\u2028", "a/x.json": `{"k": "v"}`, "logo.png": "", "z.txt": "\x01\t\"\\",
	})
	want, err := json.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	if err := Encode(&got, tree); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Bytes(), want) {
		t.Errorf("Encode differs from json.Marshal at byte %d:\n got  %s\n want %s", firstDiff(got.Bytes(), want), got.Bytes(), want)
	}
}

// TestEncode_LargeSourceIsStreamed (#80): writing an artifact's source does not
// build its escaped JSON in memory. A 64 MB source allocates far less than its
// size (json.Marshal allocates about 2 to 3 times it).
func TestEncode_LargeSourceIsStreamed(t *testing.T) {
	const size = 64 << 20
	tree := artifactTree(map[string]string{"data.csv": strings.Repeat("abcdefghij,<0123456789>\n", size/24)})
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if err := Encode(discardWriter{}, tree); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if got := after.TotalAlloc - before.TotalAlloc; got > size/8 {
		t.Errorf("Encode allocated %d MB for a %d MB source; want under %d MB (streamed)", got>>20, size>>20, size/8>>20)
	}
}

type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error)       { return len(p), nil }
func (discardWriter) WriteString(s string) (int, error) { return len(s), nil }

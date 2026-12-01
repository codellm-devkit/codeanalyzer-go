package emit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"unicode/utf8"

	"github.com/codellm-devkit/codeanalyzer-go/internal/schema"
)

// The artifacts are written one at a time, and each source is escaped straight
// to w (#80). json.Marshal of an artifact would build the escaped source in a
// growing buffer and then copy it: 2 to 3 times a large file's size.

// artifactsHoleKey stands in for the artifacts when the envelope is marshalled.
// No artifact path contains a NUL byte, so it is not a real key.
const artifactsHoleKey = "\x00artifacts"

// sourceMarker stands in for a non-empty source when one artifact is
// marshalled; the real source is streamed in its place.
const sourceMarker = "\x00source"

// artifactsHole is the bytes json.Marshal writes for the stand-in map.
var artifactsHole = func() []byte {
	b, err := json.Marshal(map[string]schema.Artifact{artifactsHoleKey: {}})
	if err != nil {
		panic(err)
	}
	return b
}()

var sourceNeedle = func() []byte {
	b, err := json.Marshal(sourceMarker)
	if err != nil {
		panic(err)
	}
	return append([]byte(`"source":`), b...)
}()

// writeWithArtifacts writes seg, with the stand-in artifacts map replaced by
// arts written one at a time. With no artifacts it writes seg unchanged.
func writeWithArtifacts(w io.Writer, seg []byte, arts map[string]schema.Artifact) error {
	if len(arts) == 0 {
		_, err := w.Write(seg)
		return err
	}
	i := bytes.Index(seg, artifactsHole)
	if i < 0 {
		return fmt.Errorf("emit: no artifacts stand-in in the envelope")
	}
	if _, err := w.Write(seg[:i]); err != nil {
		return err
	}
	if err := writeArtifacts(w, arts); err != nil {
		return err
	}
	_, err := w.Write(seg[i+len(artifactsHole):])
	return err
}

// writeArtifacts writes arts as json.Marshal writes the map: keys in sorted
// order, each a JSON string.
func writeArtifacts(w io.Writer, arts map[string]schema.Artifact) error {
	keys := make([]string, 0, len(arts))
	for k := range arts {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if _, err := io.WriteString(w, "{"); err != nil {
		return err
	}
	for i, k := range keys {
		if i > 0 {
			if _, err := io.WriteString(w, ","); err != nil {
				return err
			}
		}
		if err := writeJSONString(w, k); err != nil {
			return err
		}
		if _, err := io.WriteString(w, ":"); err != nil {
			return err
		}
		if err := writeArtifact(w, arts[k]); err != nil {
			return err
		}
	}
	_, err := io.WriteString(w, "}")
	return err
}

// writeArtifact writes a as json.Marshal does, with its source streamed.
func writeArtifact(w io.Writer, a schema.Artifact) error {
	src := a.Source
	if src != "" {
		a.Source = sourceMarker
	}
	data, err := json.Marshal(a)
	if err != nil {
		return err
	}
	if src == "" {
		_, err = w.Write(data)
		return err
	}
	i := bytes.Index(data, sourceNeedle)
	if i < 0 {
		return fmt.Errorf("emit: no source stand-in in artifact %s", a.Path)
	}
	if _, err := w.Write(data[:i+len(`"source":`)]); err != nil {
		return err
	}
	if err := writeJSONString(w, src); err != nil {
		return err
	}
	_, err = w.Write(data[i+len(sourceNeedle):])
	return err
}

// asciiEscapes holds, for each ASCII byte that encoding/json escapes, its
// escape; "" means the byte is written as it is. Built once, so a large source
// full of '<' or newlines makes no per-byte allocation.
var asciiEscapes = func() (t [utf8.RuneSelf]string) {
	const hexDigits = "0123456789abcdef"
	for b := range byte(0x20) {
		t[b] = `\u00` + string(hexDigits[b>>4]) + string(hexDigits[b&0xF])
	}
	t['"'], t['\\'] = `\"`, `\\`
	t['\b'], t['\f'], t['\n'], t['\r'], t['\t'] = `\b`, `\f`, `\n`, `\r`, `\t`
	t['<'], t['>'], t['&'] = `\u003c`, `\u003e`, `\u0026`
	return t
}()

// invalidUTF8 is how encoding/json writes one invalid UTF-8 byte: Go 1.26
// escapes it as \ufffd, Go 1.27 writes the character U+FFFD. Asking
// encoding/json keeps writeJSONString byte-identical to json.Marshal on the Go
// that builds cango.
var invalidUTF8 = func() string {
	b, err := json.Marshal("\xff")
	if err != nil || len(b) < 2 {
		return `\ufffd`
	}
	return string(b[1 : len(b)-1])
}()

// writeJSONString writes s as a JSON string, byte for byte as encoding/json
// writes it with HTML escaping (its default): '<', '>' and '&' as \u003c,
// \u003e, \u0026; \b \f \n \r \t; other bytes below 0x20 as \u00XX; U+2028
// and U+2029 escaped; each invalid UTF-8 byte as U+FFFD, written the way this
// build's encoding/json writes it (invalidUTF8). Runs of plain bytes are written
// as they are, so no escaped copy of s is built.
func writeJSONString(w io.Writer, s string) error {
	if _, err := io.WriteString(w, `"`); err != nil {
		return err
	}
	start := 0
	flush := func(i int, esc string) error {
		if start < i {
			if _, err := io.WriteString(w, s[start:i]); err != nil {
				return err
			}
		}
		_, err := io.WriteString(w, esc)
		return err
	}
	for i := 0; i < len(s); {
		b := s[i]
		if b < utf8.RuneSelf {
			esc := asciiEscapes[b]
			if esc == "" {
				i++
				continue
			}
			if err := flush(i, esc); err != nil {
				return err
			}
			i++
			start = i
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		var esc string
		switch {
		case r == utf8.RuneError && size == 1:
			esc = invalidUTF8
		case r == '\u2028':
			esc = `\u2028`
		case r == '\u2029':
			esc = `\u2029`
		default:
			i += size
			continue
		}
		if err := flush(i, esc); err != nil {
			return err
		}
		i += size
		start = i
	}
	if start < len(s) {
		if _, err := io.WriteString(w, s[start:]); err != nil {
			return err
		}
	}
	_, err := io.WriteString(w, `"`)
	return err
}

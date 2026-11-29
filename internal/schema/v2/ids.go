package v2

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Group A vocabulary: the `can://` durable-id grammar (>= callable) and the
// `@line:col` ordinal-id grammar (< callable), plus span construction. These
// helpers are pure so they can be tested in isolation and reused verbatim by
// the deferred L3/L4 train (which must not re-decide id or span shape).
//
// Durable id grammar (the app segment is outermost so a polyglot app shares one
// `can://<namespace>/<app>` prefix across languages; the language follows it):
//
//	can://<namespace>/<app>/<lang>/<file>                  module
//	can://<namespace>/<app>/<lang>/<file>/<Type>           type
//	can://<namespace>/<app>/<lang>/<file>/<Type>/<Method>  method
//	can://<namespace>/<app>/<lang>/<file>/<Name>           package-level function
//	can://myapp/myapp/go/util.go/Hasher/Hash               e.g. a method
//
// Each member segment is the bare name: the package import path is dropped (it is
// always before the last dot of the signature, and Go names contain no dots).
// Closures nest under their enclosing callable as closure_N.
//
// External (out-of-project) symbols are language-neutral:
//
//	can://<namespace>/<app>/@external/<import-path>/<Type>/<Member>
//	can://myapp/myapp/@external/strings/Builder/WriteString
//
// Ordinal id grammar (statements and synthetic vertices, addressed WITHIN their
// callable):
//
//	<callable-id>@<line>:<col>   e.g. …/Hasher/Hash@15:2
//	<callable-id>@<tag>          e.g. …/Hasher/Hash@entry
//
// The delimiters `/`, `@`, `:` are fixed by the keystone; do not substitute.
const (
	scheme = "can://"
	// idSep joins containment segments in a durable id.
	idSep = "/"
	// ordinalSep separates a callable id from an ordinal (line:col or @tag).
	ordinalSep = "@"
)

// Identity holds validated raw names and their canonical root.
type Identity struct {
	Namespace       string
	ApplicationName string
	ApplicationID   string
}

// ResolveIdentity validates raw names, defaulting an omitted namespace to appName.
func ResolveIdentity(appName string, namespace *string) (Identity, error) {
	ns := appName
	if namespace != nil {
		ns = *namespace
	}
	for _, s := range []string{appName, ns} {
		if !utf8.ValidString(s) || strings.TrimSpace(s) == "" || s == "." || s == ".." || strings.ContainsAny(s, "/\\") {
			return Identity{}, fmt.Errorf("invalid application identity segment %q", s)
		}
		for _, r := range s {
			if unicode.IsControl(r) {
				return Identity{}, fmt.Errorf("control character in identity")
			}
		}
	}
	return Identity{Namespace: ns, ApplicationName: appName, ApplicationID: AppID(appName, ns)}, nil
}
func encodeSegment(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for _, c := range []byte(s) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-._~", rune(c)) {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&15])
		}
	}
	return b.String()
}

// AppID encodes resolved, validated names into a canonical application root.
func AppID(app, namespace string) string {
	return scheme + encodeSegment(namespace) + "/" + encodeSegment(app)
}

// ModuleID builds a module id from the application id and the module's file
// path relative to the input root (forward-slashed, no leading slash, no "..").
// The language segment is fixed to the package Language constant so callers
// cannot drift it.
func ModuleID(appID, relPath string) string {
	return appID + idSep + Language + idSep + normalizePath(relPath)
}

// PackageID builds the id of a :Package node: the version-less purl
// pkg:<ecosystem>/<name> (spec v2-artifacts). The sibling analyzers use the same
// form (pkg:pypi/<name>, pkg:npm/<name>), so every analyzer of one repository
// converges on one package node. It is the one place a package id is built.
func PackageID(ecosystem, name string) string {
	return "pkg:" + ecosystem + "/" + name
}

// ExternalID builds the id of an out-of-project symbol:
// <app-id>/@external/<import-path>/<Type>/<Member> (or .../<Name> for a
// package-level function). sig is the callee signature without the import-path
// prefix ("Client.Zone"); its dots become path segments, matching the in-project
// form. It is language-neutral. An empty sig (an import-level ghost, no symbol)
// yields <app-id>/@external/<import-path>.
func ExternalID(appID, importPath, sig string) string {
	if sig == "" {
		return appID + idSep + "@external" + idSep + importPath
	}
	return appID + idSep + "@external" + idSep + importPath + idSep + strings.ReplaceAll(sig, ".", idSep)
}

// DisambiguateExternalIDs gives every external callee a distinct id. plain maps a
// callee's full signature to its ExternalID. The dot-to-segment rule is not
// injective: a method Box.Put in package example.com/dep and a function Put in
// package example.com/dep/Box both give example.com/dep/Box/Put. A callee whose
// plain id is unique keeps it, so every id that was already emitted is unchanged.
// Callees that share a plain id each get ":" plus the first 16 hex digits of the
// SHA-256 of their own full signature. That suffix depends only on the callee, not
// on which other callees are present or in what order, so an id is stable while
// the collision lasts and no callee overwrites another.
func DisambiguateExternalIDs(plain map[string]string) map[string]string {
	count := make(map[string]int, len(plain))
	for _, id := range plain {
		count[id]++
	}
	out := make(map[string]string, len(plain))
	for fullSig, id := range plain {
		if count[id] > 1 {
			sum := sha256.Sum256([]byte(fullSig))
			id += ":" + hex.EncodeToString(sum[:8])
		}
		out[fullSig] = id
	}
	return out
}

// memberName is the member segment a symbol contributes under its parent: the
// part of its signature after the last dot. The package import path is always
// before that dot and Go identifiers contain no dots, so this strips the path
// and keeps the bare name (a function or type name, a method name, or a closure
// name such as closure_1). Precedent: codeanalyzer-typescript idFromSig and
// codeanalyzer-python child_id.
func memberName(sig string) string {
	if i := strings.LastIndex(sig, "."); i >= 0 {
		return sig[i+1:]
	}
	return sig
}

// GlobalOrdinal joins a callable id and a local ordinal: callableID + local
// when local already starts with "@" (a tag), else callableID + "@" + local
// (a "<line>:<col>" position).
func GlobalOrdinal(callableID, local string) string {
	if strings.HasPrefix(local, ordinalSep) {
		return callableID + local
	}
	return callableID + ordinalSep + local
}

// TypeID builds a type id under its module: <module>/<Type>. sig is the type's
// signatureOf() output; the package path is dropped (see memberName).
func TypeID(moduleID, sig string) string {
	return moduleID + idSep + memberName(sig)
}

// CallableID builds a callable id under its parent: <Type>/<Method> for a
// method (parent is the receiver Type id), <module>/<Name> for a package-level
// function (parent is the Module id), <enclosing>/closure_N for a closure. sig is
// the callable's signatureOf() output; the package path is dropped (see memberName).
func CallableID(parentID, sig string) string {
	return parentID + idSep + memberName(sig)
}

// OrdinalID addresses a real body node (statement / call) within its callable
// by source position: <callable-id>@<line>:<col>. Both line and col are
// required — a bare line is not unique within a callable.
func OrdinalID(callableID string, line, col int) string {
	return callableID + ordinalSep + itoa(line) + ":" + itoa(col)
}

// TagID addresses a synthetic vertex within its callable by tag:
// <callable-id>@<tag> (e.g. "entry", "exit", "formal_in:0").
func TagID(callableID, tag string) string {
	return callableID + ordinalSep + tag
}

// LocalID is the key a real body node is stored under inside body{}: the bare
// "<line>:<col>" ordinal (the id relative to the enclosing callable).
func LocalID(line, col int) string {
	return itoa(line) + ":" + itoa(col)
}

// CallBodyKeys returns the body-map key of each call site, given every site's
// [line, col] in recording order (ast.Inspect pre-order, so a call precedes the
// calls nested in it). The first site at a position gets the bare LocalID
// "l:c"; later sites at the same position (a chained call such as s.A().B()
// starts where s.A() does) get "l:c/2", "l:c/3", … This is the single source of
// call-node keys, shared by the L1 emitter and the L3 body builder so both
// produce byte-identical keys.
func CallBodyKeys(positions [][2]int) []string {
	keys := make([]string, len(positions))
	seen := make(map[[2]int]int, len(positions))
	for i, p := range positions {
		seen[p]++
		keys[i] = LocalID(p[0], p[1])
		if n := seen[p]; n > 1 {
			keys[i] += "/" + itoa(n)
		}
	}
	return keys
}

// NewSpan builds a Span from 1-based line/col positions and the [from, to) UTF-8
// byte offsets into module.source. Byte offsets are what make source slicing
// O(1); line:col is what addresses and displays.
func NewSpan(startLine, startCol, endLine, endCol, fromByte, toByte int) Span {
	return Span{
		Start: [2]int{startLine, startCol},
		End:   [2]int{endLine, endCol},
		Bytes: [2]int{fromByte, toByte},
	}
}

// Slice returns the node's source text: module source sliced by the span's byte
// offsets. It is the O(1) replacement for the v1 per-node `code` field. Out-of-
// range or inverted offsets yield "" rather than panicking, so a malformed span
// degrades gracefully.
func (s Span) Slice(source string) string {
	from, to := s.Bytes[0], s.Bytes[1]
	if from < 0 || to > len(source) || from > to {
		return ""
	}
	return source[from:to]
}

// normalizePath makes a relative file path safe for a can:// segment: forward
// slashes, no leading slash. Callers are responsible for passing a path already
// relative to the input root (no "..").
func normalizePath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	return strings.TrimPrefix(p, "/")
}

// itoa is a tiny non-allocating-path integer formatter for id assembly, kept
// local so this file has no fmt dependency for its hot path.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

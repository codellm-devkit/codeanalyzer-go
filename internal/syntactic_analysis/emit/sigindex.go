package emit

import (
	"github.com/codellm-devkit/codeanalyzer-go/internal/model"
	"github.com/codellm-devkit/codeanalyzer-go/internal/schema"
)

// sigIndex maps a model callable signature to its can:// callable id.
//
// The model identifies every callable by its signatureOf() string and uses that string
// as call-graph edge endpoints and as a call site's backfilled callee. The output
// addresses callables by durable can:// id. The L2 refinement therefore needs a
// signature→id translation: this index is built in one pass over the same tree
// the emitter walks, using the SAME id builders emitCallable uses, so an id here
// is byte-identical to the id the callable node carries. That is what lets the
// L2 gate assert "no dangling endpoints" — every edge endpoint resolves to a
// real node id.
//
// Signatures are ALMOST globally unique (a method signature embeds its receiver
// type), with one exception: package-level `func init()` and `func _()`. Go
// permits many of them per file, and they share the signature "<pkgpath>.init"
// or "<pkgpath>._". The symbol table gives the second and later ones a ":N"
// suffix (see fileDeclSignature), so each one has its own signature and therefore its
// own can:// id, call-graph endpoint and map key. A signature is then unique
// per declaring file, and the flat map below is unambiguous except across files
// that each declare an init.
//
// The index keeps two maps: a flat signature→id (deterministic on collision —
// smallest id wins) for the unique common case, and a (signature,path)→id map
// that resolves a signature declared in a specific file. See idFor /
// idForWithPath.
type sigIndex struct {
	bySig     map[string]string
	bySigPath map[sigPathKey]string
	// externals maps a library callee's full signature to its @external id.
	externals map[string]string
}

type sigPathKey struct {
	sig  string
	path string
}

// buildSigIndex walks the symbol table and records, for every callable
// (functions, methods, and nested closures), signature → can:// id. It mirrors
// emitModule/emitType/emitCallable's parent-id computation exactly.
func buildSigIndex(appID string, symbolTable map[string]model.GoFile) sigIndex {
	idx := sigIndex{
		bySig:     make(map[string]string),
		bySigPath: make(map[sigPathKey]string),
	}
	for relPath, file := range symbolTable {
		modID := schema.ModuleID(appID, relPath)
		for _, fn := range file.Functions {
			idx.addCallable(modID, relPath, fn)
		}
		for _, t := range file.Types {
			for _, m := range t.Methods {
				idx.addCallable(methodParentID(appID, relPath, t, m), relPath, m)
			}
		}
	}
	return idx
}

// methodParentID is the id a method nests under. A method declared in its
// receiver type's file nests under that type's id. A method declared in another
// file nests under the same type in the DECLARING file's module, so its id names
// where the method is written (spec go-ids § Amendment). The JSON node itself
// stays in the receiver type's callables{}; only its id moves. modRel is the
// receiver's module (the file the type lives in).
func methodParentID(appID, modRel string, t model.GoType, c model.GoCallable) string {
	mod := modRel
	if c.Path != "" {
		mod = c.Path
	}
	return schema.TypeID(schema.ModuleID(appID, mod), t.Signature)
}

// addCallable records one callable and recurses into its closures, matching the
// id nesting emitCallable produces. relPath is the module file this callable is
// reached through; it keys the disambiguating (signature,path) entry.
func (idx sigIndex) addCallable(parentID, relPath string, c model.GoCallable) {
	callID := schema.CallableID(parentID, c.Signature)

	// Flat entry: deterministic on collision — keep the lexicographically
	// smallest id so a repeated signature (package-level init) resolves to a
	// stable node even when the only information available is the bare
	// signature. (The (sig,path) map below is the precise resolver when a path
	// is known.)
	if existing, ok := idx.bySig[c.Signature]; !ok || callID < existing {
		idx.bySig[c.Signature] = callID
	}

	// Precise entry: a callable's declaring file plus its signature is unique
	// (inits within one file carry distinct :N suffixes). Call-graph
	// edges carry the declaring file (c.Path), which differs from relPath for
	// a method declared apart from its receiver type, and for the closures in
	// one; index both so either resolves.
	idx.bySigPath[sigPathKey{sig: c.Signature, path: relPath}] = callID
	if c.Path != "" && c.Path != relPath {
		idx.bySigPath[sigPathKey{sig: c.Signature, path: c.Path}] = callID
	}

	for _, inner := range c.InnerCallables {
		idx.addCallable(callID, relPath, inner)
	}
}

// idFor returns the can:// id for a model signature, or ("", false) when the
// signature names a callable outside the project (stdlib/external) — those
// resolve to no in-tree node and must not become an edge endpoint. For a
// signature shared by multiple callables (package-level init) it returns the
// deterministic smallest id; callers that know the declaring file should use
// idForWithPath for the precise node.
func (idx sigIndex) idFor(sig string) (string, bool) {
	id, ok := idx.bySig[sig]
	return id, ok
}

// resolve returns the node id for a callee signature: the in-tree callable id
// when the signature names one, else the @external id of a recorded library
// callee.
func (idx sigIndex) resolve(sig string) (string, bool) {
	if id, ok := idx.idFor(sig); ok {
		return id, true
	}
	id, ok := idx.externals[sig]
	return id, ok
}

// idForWithPath returns the can:// id for a signature declared in a specific
// file. It is the precise resolver for a non-unique signature: an init call
// site in request_id.go resolves to request_id.go's init node, not an
// arbitrary sibling's. When path is empty or no (sig,path) entry exists it
// falls back to idFor (the deterministic flat lookup), so unique signatures and
// edges that carry no source path still resolve.
func (idx sigIndex) idForWithPath(sig, path string) (string, bool) {
	if path != "" {
		if id, ok := idx.bySigPath[sigPathKey{sig: sig, path: path}]; ok {
			return id, true
		}
	}
	return idx.idFor(sig)
}

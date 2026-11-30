// Package model is the analyzer's internal fact model. The parser, the
// resolver and the call-graph builder fill it, and the emitter
// (internal/syntactic_analysis/emit) converts it to the canonical schema
// (internal/schema). It is serialized only to the debugging file
// analysis_cache.json, which nothing reads back.
//
// The root object is GoApplication{symbol_table, call_graph}.
package model

import "go/token"

// ─── Leaf models ─────────────────────────────────────────────────────────────

// GoImport represents a single import declaration in a Go source file.
type GoImport struct {
	Module    string `json:"module"`
	Alias     string `json:"alias,omitempty"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
}

// GoComment represents a comment (line, block, or doc comment).
type GoComment struct {
	Content      string `json:"content"`
	StartLine    int    `json:"start_line"`
	EndLine      int    `json:"end_line"`
	StartColumn  int    `json:"start_column"`
	EndColumn    int    `json:"end_column"`
	IsDocComment bool   `json:"is_doc_comment"`
}

// GoParameter represents a single parameter of a callable.
type GoParameter struct {
	Name       string `json:"name"`
	Type       string `json:"type"`
	IsVariadic bool   `json:"is_variadic"`
	StartLine  int    `json:"start_line"`
	EndLine    int    `json:"end_line"`
}

// GoVariableDeclaration represents a variable declaration (var/short-assign).
type GoVariableDeclaration struct {
	Name        string `json:"name"`
	Type        string `json:"type,omitempty"`
	Initializer string `json:"initializer,omitempty"`
	Scope       string `json:"scope"` // "package" | "function"
	StartLine   int    `json:"start_line"`
	EndLine     int    `json:"end_line"`
	StartColumn int    `json:"start_column"`
	EndColumn   int    `json:"end_column"`
}

// GoField represents a struct field, including its struct tags.
type GoField struct {
	Name       string            `json:"name"`
	Type       string            `json:"type"`
	Comments   []GoComment       `json:"comments"`
	Tags       map[string]string `json:"tags"` // parsed struct tags, e.g. {"json": "name,omitempty"}
	IsExported bool              `json:"is_exported"`
	IsEmbedded bool              `json:"is_embedded"` // anonymous/embedded field
	StartLine  int               `json:"start_line"`
	EndLine    int               `json:"end_line"`
}

// GoSymbol represents a symbol accessed inside a callable.
type GoSymbol struct {
	Name          string `json:"name"`
	Scope         string `json:"scope"` // "local" | "package" | "external"
	Kind          string `json:"kind"`  // "variable" | "function" | "type" | "constant"
	Type          string `json:"type,omitempty"`
	QualifiedName string `json:"qualified_name,omitempty"`
	IsBuiltin     bool   `json:"is_builtin"`
	Lineno        int    `json:"lineno"`
	ColOffset     int    `json:"col_offset"`
}

// ─── Call site ────────────────────────────────────────────────────────────────

// GoCallsite represents a single call expression inside a callable.
// callee_signature is null when first recorded; the resolver backfills it
// during call-graph construction (never during symbol-table build).
type GoCallsite struct {
	MethodName      string   `json:"method_name"`
	ReceiverExpr    string   `json:"receiver_expr,omitempty"`
	ReceiverType    string   `json:"receiver_type,omitempty"`
	ArgumentTypes   []string `json:"argument_types"`
	ReturnType      string   `json:"return_type,omitempty"`
	CalleeSignature *string  `json:"callee_signature"` // null until resolved
	// CalleeImportPath is the callee's package import path, set only when the
	// resolved callee is an external (library) function; see GoApplication.Externals.
	CalleeImportPath  string `json:"callee_import_path,omitempty"`
	IsConstructorCall bool   `json:"is_constructor_call"`
	IsGoroutine       bool   `json:"is_goroutine"`          // true when preceded by `go` keyword
	IsDeferred        bool   `json:"is_deferred,omitempty"` // true when preceded by `defer` keyword
	StartLine         int    `json:"start_line"`
	StartColumn       int    `json:"start_column"`
	EndLine           int    `json:"end_line"`
	EndColumn         int    `json:"end_column"`
	// Lparen is the call's raw CallExpr.Lparen in the builder's FileSet: the
	// in-memory join key from an L1 site to its *ast.CallExpr (L3 body nodes,
	// and go/ssa CallCommon.Pos() at L4). Never serialized; meaningless once
	// the FileSet is gone.
	Lparen token.Pos `json:"-"`
}

// ─── Callable ─────────────────────────────────────────────────────────────────

// GoCallable represents a function, method, or function literal in Go.
// receiver_type / receiver_name are non-empty for methods; empty for functions.
type GoCallable struct {
	Name string `json:"name"`
	// Path is the declaring file (a symbol_table key). A closure carries its
	// enclosing callable's declaring file, so the model's inner_callables have a path.
	Path                 string                  `json:"path"`
	Signature            string                  `json:"signature"` // signatureOf() output — edge id
	Comments             []GoComment             `json:"comments"`
	Parameters           []GoParameter           `json:"parameters"`
	ReturnType           string                  `json:"return_type"`  // joined, e.g. "(int, error)"
	ReturnTypes          []string                `json:"return_types"` // Go extension: individual return types
	Code                 string                  `json:"code,omitempty"`
	StartLine            int                     `json:"start_line"`
	EndLine              int                     `json:"end_line"`
	CodeStartLine        int                     `json:"code_start_line"`
	AccessedSymbols      []GoSymbol              `json:"accessed_symbols"`
	CallSites            []GoCallsite            `json:"call_sites"`
	InnerCallables       map[string]GoCallable   `json:"inner_callables"`
	LocalVariables       []GoVariableDeclaration `json:"local_variables"`
	CyclomaticComplexity int                     `json:"cyclomatic_complexity"`
	IsEntrypoint         bool                    `json:"is_entrypoint"`
	EntrypointFramework  string                  `json:"entrypoint_framework,omitempty"`
	ReceiverType         string                  `json:"receiver_type,omitempty"` // e.g. "*MyStruct"
	ReceiverName         string                  `json:"receiver_name,omitempty"` // e.g. "r"
	IsExported           bool                    `json:"is_exported"`
}

// ─── Type (struct or interface) ───────────────────────────────────────────────

// GoType represents a named Go type — either a struct (is_interface=false) or
// an interface (is_interface=true). This unified model mirrors Go's native type
// system where both are types.Named with different Underlying() values.
//
// base_types carries: embedded struct types (for structs) and the method-set
// signatures of satisfied interfaces (for both) — the Go analog of base_classes.
type GoType struct {
	Name        string                `json:"name"`
	Signature   string                `json:"signature"` // signatureOf() output
	Comments    []GoComment           `json:"comments"`
	Code        string                `json:"code,omitempty"`
	IsInterface bool                  `json:"is_interface"`
	TypeKind    string                `json:"type_kind,omitempty"` // struct | interface | alias | defined
	IsExported  bool                  `json:"is_exported"`
	Fields      []GoField             `json:"fields"`      // empty for interfaces
	Methods     map[string]GoCallable `json:"methods"`     // sig → callable
	BaseTypes   []string              `json:"base_types"`  // embedded types + satisfied interface sigs
	InnerTypes  map[string]GoType     `json:"inner_types"` // Go doesn't nest, but preserves spine
	StartLine   int                   `json:"start_line"`
	EndLine     int                   `json:"end_line"`
}

// ─── File (Module analog) ─────────────────────────────────────────────────────

// GoFile is the Module analog for Go: one compilation unit (source file).
// symbol_table is keyed by file path relative to the project root.
type GoFile struct {
	FilePath    string                  `json:"file_path"`
	PackageName string                  `json:"module_name"` // JSON key = module_name for spine compat
	Imports     []GoImport              `json:"imports"`
	Comments    []GoComment             `json:"comments"`
	Types       map[string]GoType       `json:"classes"` // JSON key = classes for spine compat
	Functions   map[string]GoCallable   `json:"functions"`
	Variables   []GoVariableDeclaration `json:"variables"`
	// Caching metadata
	ContentHash  *string  `json:"content_hash"`
	LastModified *float64 `json:"last_modified"`
	FileSize     *int64   `json:"file_size"`
}

// ─── Call graph edge ──────────────────────────────────────────────────────────

// GoCallEdge is an identity-only call-graph edge. source and target are
// GoCallable.signature strings that must exist in the symbol table.
type GoCallEdge struct {
	Source     string            `json:"source"`
	Target     string            `json:"target"`
	Type       string            `json:"type"`       // always "CALL_DEP"
	Weight     int               `json:"weight"`     // accumulated when merging backends
	Provenance []string          `json:"provenance"` // e.g. ["go/types"]
	Tags       map[string]string `json:"tags"`

	// SourcePath is the relative file in which the source callable is declared.
	// A signature is not globally unique for package-level init functions: Go
	// permits many `func init()` per package (one per file), all sharing the
	// signature "<pkgpath>.init". Those are distinct callables with distinct
	// can:// ids (the id embeds the declaring file via its module), so the output
	// emitter needs this to resolve the edge's source to the SPECIFIC init that
	// owns the call site rather than to an arbitrary one. Empty for callables
	// whose signature is already unique (the common case). Internal-only; not
	// part of the output schema.
	SourcePath string `json:"-"`

	// TargetPath is the relative file declaring the target callable, set only
	// when the signature alone may not name it: a VTA target can be a closure
	// of a package-level init ("<pkg>.init.closure_1" repeats once per file
	// with an init). Empty for L2 edges (a static call never targets an init
	// or a closure) and for an external target. Internal-only, like SourcePath.
	TargetPath string `json:"-"`
}

// ─── Root object ──────────────────────────────────────────────────────────────

// GoApplication is the root of analysis.json. The SDK facade deserializes this.
type GoApplication struct {
	SymbolTable map[string]GoFile         `json:"symbol_table"` // file_path → GoFile
	CallGraph   []GoCallEdge              `json:"call_graph"`   // identity-only edges
	Entrypoints map[string][]GoEntrypoint `json:"entrypoints"`  // optional, default {}
	// Externals holds the library (out-of-project) functions the resolver saw
	// called, keyed by the full callee signature ("<importpath>.[Type.]Name").
	Externals map[string]GoExternalCallee `json:"externals,omitempty"`
	// Repository holds the repository-artifact facts (non-.go project files and
	// go.mod/go.sum dependencies), set by the analyzer after symbol-table
	// construction. Never cached or serialized in the model: it is recomputed
	// on every run, since it reads files outside the analyzed Go source.
	Repository *RepositoryFacts `json:"-"`
}

// RepositoryFacts is the repository-artifact layer (spec artifacts): every
// non-.go project file as an artifact, and the go.mod requires as dependencies.
type RepositoryFacts struct {
	// Artifacts is keyed by repo-relative POSIX path.
	Artifacts map[string]GoArtifact
	// Dependencies is sorted by module path.
	Dependencies []GoDependency
}

// GoArtifact is one non-.go project file.
type GoArtifact struct {
	Path       string
	Format     string
	Roles      []string
	SizeBytes  int64
	SHA256     string
	Source     string // whole file text, only when --artifact-text is on
	Extraction string // none | full
}

// GoDependency is one go.mod require, evidence-tagged by go.sum.
type GoDependency struct {
	Name            string
	Ecosystem       string
	Spec            string
	Kind            string
	Direct          bool
	LockedVersion   string   // go.sum version of Spec, when both its h1 and /go.mod lines exist
	LockedIn        string   // path of the go.sum artifact that gave LockedVersion
	ReplacedBy      string   // go.mod replace target: "<path>@<version>", or a local directory
	DeclaredIn      string   // path of the go.mod artifact
	ProvidesImports []string // project import paths that resolve to this module
	Prov            []string // declared | lockfile
}

// GoExternalCallee describes a library function or method called from the
// project. Params exclude the receiver; unnamed parameters are named "_<i>".
type GoExternalCallee struct {
	ImportPath string        `json:"import_path"`
	Sig        string        `json:"signature"` // callee signature without the "<importpath>." prefix
	Name       string        `json:"name"`
	Params     []GoParameter `json:"parameters"`
	ReturnType string        `json:"return_type,omitempty"`
	// Receiver is the method receiver (nil for a plain function): named by the
	// receiver variable, or "_recv" when unnamed or "_"; typed by the origin's
	// receiver type string.
	Receiver *GoParameter `json:"receiver,omitempty"`
}

// GoEntrypoint marks a callable as a framework entry point.
type GoEntrypoint struct {
	Signature       string            `json:"signature"`
	Framework       string            `json:"framework"`
	DetectionSource string            `json:"detection_source"`
	Tags            map[string]string `json:"tags"`
}

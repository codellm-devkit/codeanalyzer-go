// Package repository collects the repository-artifact layer (spec
// docs/design/specs/v2-artifacts.md): every non-.go project file as an artifact,
// and the go.mod requires as dependencies, with go.sum supplying locked versions.
//
// It reads files outside the Go source the symbol table sees, so it runs on every
// analysis (never from the cache) and is independent of the analysis level.
package repository

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/codellm-devkit/codeanalyzer-go/internal/schema"
	"github.com/codellm-devkit/codeanalyzer-go/internal/utils"
	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/tools/go/packages"
)

// Ecosystem is the purl type used for Go modules (pkg:golang/<module-path>).
const Ecosystem = "golang"

// Options controls discovery.
type Options struct {
	// CaptureText puts each text artifact's whole source into Source (--artifact-text).
	CaptureText bool
	// OutputDir and CacheDir are the tool's own output locations. When either lies
	// inside the project, its files are not artifacts: a run that writes analysis.json
	// into the project must not capture the previous run's output. Each is skipped
	// whole, unless it holds the project root (that would empty the inventory); then
	// only the output files in OutputDir are skipped.
	OutputDir string
	CacheDir  string
	// GraphFile is the graph.cypher that --emit neo4j writes when no OutputDir is
	// set (in the current directory). It is skipped too.
	GraphFile string
	// Imports, when non-nil, are the project's import paths for provides_imports.
	// A -t run sets it (LoadImports), because its symbol table holds only the
	// target packages. Nil means: read them from the symbol table.
	Imports []string
}

// outputFileNames are the files this tool writes into OutputDir.
var outputFileNames = map[string]bool{"analysis.json": true, "graph.cypher": true}

// Discover returns every non-.go regular file under root as an artifact, keyed by
// its repo-relative POSIX path. Files are visited in lexical order.
//
// It skips what the Go analysis skips (utils.IsVendored: vendor, testdata and
// .git, also when .git is a file), and this tool's own outputs (Options).
//
// The root, OutputDir and CacheDir are resolved through symlinks before the walk.
// filepath.WalkDir does not follow a symlink at the root, so a project reached
// through one would otherwise yield no artifacts at all. A symlinked file inside
// the tree is followed when its target is a file inside the project, and is
// recorded under the link's path (a symlinked go.mod, #73). Any other symlink,
// including one to a directory, is skipped, so discovery never leaves the
// project root.
func Discover(root string, opts Options) (map[string]schema.GoArtifact, error) {
	absRoot, err := resolveDir(root)
	if err != nil {
		return nil, fmt.Errorf("resolving project root: %w", err)
	}
	outDir, err := optionalDir(opts.OutputDir)
	if err != nil {
		return nil, fmt.Errorf("resolving output directory: %w", err)
	}
	cacheDir, err := optionalDir(opts.CacheDir)
	if err != nil {
		return nil, fmt.Errorf("resolving cache directory: %w", err)
	}
	graphFile, err := optionalFile(opts.GraphFile)
	if err != nil {
		return nil, fmt.Errorf("resolving graph file: %w", err)
	}
	skipDirs := map[string]bool{}
	for _, d := range []string{outDir, cacheDir} {
		if d == "" {
			continue
		}
		if utils.IsWithin(d, absRoot) {
			utils.Warn("repository: not skipping %s: it holds the project; only this tool's output files in it are skipped", d)
			continue
		}
		skipDirs[d] = true
	}
	out := map[string]schema.GoArtifact{}
	err = filepath.WalkDir(absRoot, func(p string, d fs.DirEntry, werr error) error {
		rel, err := filepath.Rel(absRoot, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if werr != nil {
			if p == absRoot {
				return werr
			}
			// An entry that cannot be listed or stat'ed is skipped, not fatal: one
			// unreadable directory must not cost the whole analysis. The warning names
			// it, so the omission is visible rather than silent.
			utils.Warn("repository: skipping %s: %v", rel, werr)
			return nil
		}
		if p != absRoot && utils.IsVendored(rel) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if skipDirs[p] {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(d.Name(), ".go") || p == graphFile ||
			(outDir != "" && filepath.Dir(p) == outDir && outputFileNames[d.Name()]) {
			return nil
		}
		var info fs.FileInfo
		switch {
		case d.Type().IsRegular():
			info, err = d.Info()
		case d.Type()&fs.ModeSymlink != 0:
			info, err = followSymlink(absRoot, p)
			if info == nil && err == nil {
				return nil
			}
		default:
			return nil
		}
		if err != nil {
			utils.Warn("repository: skipping %s: %v", rel, err)
			return nil
		}
		art, err := readArtifact(p, info, rel, opts.CaptureText)
		if err != nil {
			// A file that vanished, became unreadable, or changed while it was read
			// mid-walk. None of these is a project-level failure.
			utils.Warn("repository: skipping %s: %v", rel, err)
			return nil
		}
		out[art.Path] = art
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("artifact discovery: %w", err)
	}
	return out, nil
}

// followSymlink returns the stat of the file a symlink at p points to, when
// that is a regular file inside root that discovery would not skip. Otherwise
// it returns nil: a link to a directory silently (directories are never
// followed), a link that leaves the project or ends in a skipped path with a
// warning, so no file outside the project, or under .git, is ever read.
func followSymlink(root, p string) (fs.FileInfo, error) {
	target, err := filepath.EvalSymlinks(p)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(target)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, nil
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("symlink to a non-regular file")
	}
	if !utils.IsWithin(root, target) {
		return nil, fmt.Errorf("symlink to outside the project")
	}
	if utils.IsVendored(utils.RelativePath(root, target)) {
		return nil, fmt.Errorf("symlink to a skipped path")
	}
	return info, nil
}

// optionalFile resolves an optional file setting; "" means unset. The file need
// not exist yet.
func optionalFile(p string) (string, error) {
	if p == "" {
		return "", nil
	}
	dir, err := resolveDir(filepath.Dir(p))
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, filepath.Base(p)), nil
}

// optionalDir resolves an optional directory setting; "" means unset.
func optionalDir(p string) (string, error) {
	if p == "" {
		return "", nil
	}
	return resolveDir(p)
}

// resolveDir returns the absolute, symlink-free form of p. p need not exist yet
// (an output directory may be created later): the longest existing ancestor is
// resolved and the missing tail is re-appended. Any error other than "does not
// exist" (a symlink loop, a permission failure) is returned rather than ignored,
// so the self-exclusion comparisons never silently turn off.
func resolveDir(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	cur, tail := abs, ""
	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			return filepath.Join(resolved, tail), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, nil
		}
		tail = filepath.Join(filepath.Base(cur), tail)
		cur = parent
	}
}

// readArtifact classifies one file the walk reported as a regular file. It reads
// the file in constant memory: one streaming pass hashes it and decides whether it
// is binary. Text source is read a second time, and only with captureText. Binary
// bytes are never captured.
//
// info is the walk's view of the entry. The opened file must be that same file,
// so a path swapped for a symlink or a device between the walk and the open is
// refused rather than read.
func readArtifact(abs string, info fs.FileInfo, rel string, captureText bool) (schema.GoArtifact, error) {
	f, err := os.Open(abs)
	if err != nil {
		return schema.GoArtifact{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return schema.GoArtifact{}, err
	}
	if !st.Mode().IsRegular() || !os.SameFile(info, st) {
		return schema.GoArtifact{}, fmt.Errorf("replaced during analysis; not the file the walk saw")
	}

	buf := copyBufs.Get().(*[]byte)
	defer copyBufs.Put(buf)
	s := newSniff()
	if _, err := io.CopyBuffer(s, onlyReader{f}, *buf); err != nil {
		return schema.GoArtifact{}, err
	}
	s.finish()
	art := schema.GoArtifact{
		Path:       rel,
		Format:     formatOf(rel, s.binary()),
		SizeBytes:  s.size,
		SHA256:     hex.EncodeToString(s.sum()),
		Extraction: "none",
	}
	switch rel {
	case "go.mod":
		art.Roles = []string{"dependency-manifest"}
	case "go.sum":
		art.Roles = []string{"lockfile"}
	}
	if !captureText || s.binary() {
		return art, nil
	}

	// Second read, for the text only.
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return schema.GoArtifact{}, err
	}
	text, err := readText(f, s.size, s.sum(), *buf)
	if err != nil {
		return schema.GoArtifact{}, err
	}
	art.Source = text
	art.Extraction = "full"
	return art, nil
}

// copyBufs holds the 32 KB copy buffers of readArtifact. io.Copy would make a
// new one for every file (#79): on a project of a few thousand small files that
// is most of what discovery allocates.
var copyBufs = sync.Pool{New: func() any { b := make([]byte, 32<<10); return &b }}

// onlyReader hides an *os.File's WriteTo, so io.CopyBuffer uses the given
// buffer and does not allocate its own.
type onlyReader struct{ io.Reader }

// readText reads r, which has size bytes, into one string allocated at that
// size (#80): a growing buffer and then a string copy cost about 3 times the
// size. The bytes must hash to want, the first pass's hash; otherwise the file
// changed in between, and its text would not match its recorded hash, so it is
// refused. buf is the copy buffer; nil makes one.
func readText(r io.Reader, size int64, want, buf []byte) (string, error) {
	if buf == nil {
		buf = make([]byte, 32<<10)
	}
	h := sha256.New()
	var text strings.Builder
	text.Grow(int(size))
	if _, err := io.CopyBuffer(io.MultiWriter(h, &text), onlyReader{r}, buf); err != nil {
		return "", err
	}
	if !bytes.Equal(h.Sum(nil), want) {
		return "", fmt.Errorf("changed while it was read; not captured")
	}
	return text.String(), nil
}

// formatOf names the file's format. go.mod and go.sum are named by their file name.
// A binary is never a Dockerfile or a requirements file, whatever its name: the
// name rules apply to text only, so binary bytes can never be captured as text.
// The rest follow the Python analyzer's enum.
func formatOf(rel string, binary bool) string {
	base := filepath.Base(rel)
	switch base {
	case "go.mod":
		return "gomod"
	case "go.sum":
		return "gosum"
	}
	if binary {
		return "binary"
	}
	switch {
	case base == "Dockerfile" || strings.HasPrefix(base, "Dockerfile.") || strings.HasSuffix(base, ".dockerfile"):
		return "dockerfile"
	case strings.HasPrefix(base, "requirements") && strings.HasSuffix(base, ".txt"):
		return "requirements"
	}
	switch strings.ToLower(filepath.Ext(base)) {
	case ".toml":
		return "toml"
	case ".yaml", ".yml":
		return "yaml"
	case ".json":
		return "json"
	case ".ini", ".cfg":
		return "ini"
	case ".properties":
		return "properties"
	}
	return "text"
}

// Facts builds the repository layer for a project: its artifacts, and the
// dependencies declared by the root go.mod. imports are the project's import
// paths (from the symbol table), used to fill provides_imports.
func Facts(root string, app *schema.GoApplication, opts Options) (*schema.RepositoryFacts, error) {
	artifacts, err := Discover(root, opts)
	if err != nil {
		return nil, err
	}
	facts := &schema.RepositoryFacts{Artifacts: artifacts}
	modPath := filepath.Join(root, "go.mod")
	modData, err := os.ReadFile(modPath)
	if err != nil {
		// No root go.mod: artifacts only, no dependencies. Any other failure (a
		// permission error, say) also drops the dependencies, so it must be said.
		if !errors.Is(err, fs.ErrNotExist) {
			utils.Warn("repository: go.mod unreadable, dependencies skipped: %v", err)
		}
		return facts, nil
	}
	f, err := modfile.Parse("go.mod", modData, nil)
	if err != nil {
		utils.Warn("repository: go.mod does not parse, dependencies skipped: %v", err)
		return facts, nil
	}
	locked := parseGoSum(filepath.Join(root, "go.sum"))
	imports := opts.Imports
	if imports == nil {
		imports = projectImports(app)
	}

	replaces := replaceIndex(f.Replace)
	deps := make([]schema.GoDependency, 0, len(f.Require))
	for _, r := range f.Require {
		dep := schema.GoDependency{
			Name:       r.Mod.Path,
			Ecosystem:  Ecosystem,
			Spec:       r.Mod.Version,
			Kind:       "runtime",
			Direct:     !r.Indirect,
			DeclaredIn: "go.mod",
			Prov:       []string{"declared"},
		}
		// go.sum records what the build uses: the replacement, when a replace
		// applies (#68). A local directory has no version and no go.sum line.
		used := r.Mod
		if rep, ok := replaces.lookup(r.Mod); ok {
			if rep.Version == "" {
				dep.ReplacedBy = rep.Path
				dep.Prov = append(dep.Prov, "replace")
			} else {
				dep.ReplacedBy = rep.Path + "@" + rep.Version
			}
			used = rep
		}
		if used.Version != "" && locked[used.Path][used.Version] {
			dep.LockedVersion = used.Version
			dep.LockedIn = "go.sum"
			dep.Prov = append(dep.Prov, "lockfile")
		}
		deps = append(deps, dep)
	}
	sort.Slice(deps, func(i, j int) bool { return deps[i].Name < deps[j].Name })
	assignImports(deps, imports)
	facts.Dependencies = deps
	return facts, nil
}

// replaceSet holds a go.mod's replace directives by module path.
type replaceSet struct {
	exact map[module.Version]module.Version // replace x v1 => ...
	any   map[string]module.Version         // replace x => ...
}

func replaceIndex(rs []*modfile.Replace) replaceSet {
	s := replaceSet{exact: map[module.Version]module.Version{}, any: map[string]module.Version{}}
	for _, r := range rs {
		if r.Old.Version != "" {
			s.exact[r.Old] = r.New
		} else {
			s.any[r.Old.Path] = r.New
		}
	}
	return s
}

// lookup returns the replacement of m, by Go's rule: a replace for m's exact
// version wins over a version-less replace of its path. A replacement with no
// version is a local directory.
func (s replaceSet) lookup(m module.Version) (module.Version, bool) {
	if r, ok := s.exact[m]; ok {
		return r, true
	}
	r, ok := s.any[m.Path]
	return r, ok
}

// parseGoSum returns, per module path and version, whether go.sum carries both
// the module's h1 line and its /go.mod line. Only such a version is a locked
// version. A missing or unreadable go.sum locks nothing.
func parseGoSum(path string) map[string]map[string]bool {
	type seen struct{ h1, gomod bool }
	entries := map[string]map[string]*seen{}
	data, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			utils.Warn("repository: go.sum unreadable, no versions locked: %v", err)
		}
		return map[string]map[string]bool{}
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 {
			continue
		}
		mod, ver := fields[0], fields[1]
		gomod := strings.HasSuffix(ver, "/go.mod")
		ver = strings.TrimSuffix(ver, "/go.mod")
		if entries[mod] == nil {
			entries[mod] = map[string]*seen{}
		}
		if entries[mod][ver] == nil {
			entries[mod][ver] = &seen{}
		}
		if gomod {
			entries[mod][ver].gomod = true
		} else {
			entries[mod][ver].h1 = true
		}
	}
	out := map[string]map[string]bool{}
	for mod, vers := range entries {
		out[mod] = map[string]bool{}
		for ver, s := range vers {
			out[mod][ver] = s.h1 && s.gomod
		}
	}
	return out
}

// projectImports is the sorted, deduplicated set of import paths the project's
// (non-test, when the symbol table was built with --skip-tests) Go files use.
// LoadImports returns the import paths of every package of the project at
// root, with a light package load: names, files and imports, no types. It
// uses the symbol table's load settings (./..., Tests: tests), so a -t run gets
// the same provides_imports as a full run. The generated test-main packages
// (*.test) are not project code and are left out.
func LoadImports(root string, tests bool) ([]string, error) {
	cfg := &packages.Config{
		Mode:  packages.NeedName | packages.NeedFiles | packages.NeedImports,
		Dir:   root,
		Tests: tests,
	}
	pkgs, err := packages.Load(cfg, "./...")
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, p := range pkgs {
		if strings.HasSuffix(p.ID, ".test") {
			continue
		}
		for imp := range p.Imports {
			seen[imp] = true
		}
	}
	return slices.Sorted(maps.Keys(seen)), nil
}

func projectImports(app *schema.GoApplication) []string {
	seen := map[string]bool{}
	for _, f := range app.SymbolTable {
		for _, imp := range f.Imports {
			seen[imp.Module] = true
		}
	}
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// assignImports gives each import to the dependency whose module path is its
// longest prefix (the path itself, or a path under it followed by "/"). An
// import matching no requirement is not recorded.
func assignImports(deps []schema.GoDependency, imports []string) {
	for _, imp := range imports {
		best := -1
		bestLen := -1
		for i, d := range deps {
			if (imp == d.Name || strings.HasPrefix(imp, d.Name+"/")) && len(d.Name) > bestLen {
				best, bestLen = i, len(d.Name)
			}
		}
		if best >= 0 {
			deps[best].ProvidesImports = append(deps[best].ProvidesImports, imp)
		}
	}
}

package emit

import (
	"github.com/codellm-devkit/codeanalyzer-go/internal/model"
	"github.com/codellm-devkit/codeanalyzer-go/internal/schema"
)

// artifactID is an artifact's durable id: the application root, then the
// artifact segment and the repo-relative path (spec artifacts).
func artifactID(appID, relPath string) string {
	return appID + "/artifact/" + relPath
}

// emitRepository maps the repository facts onto the output layer. Artifacts are
// keyed by path; dependencies keep the facts' order (sorted by module path) and
// point at their go.mod artifact, and a locked one at its go.sum artifact, by id. A nil facts set emits nothing.
func emitRepository(appID string, facts *model.RepositoryFacts) (map[string]schema.Artifact, []schema.Dependency) {
	if facts == nil {
		return nil, nil
	}
	var arts map[string]schema.Artifact
	if len(facts.Artifacts) > 0 {
		arts = make(map[string]schema.Artifact, len(facts.Artifacts))
		for path, a := range facts.Artifacts {
			arts[path] = schema.Artifact{
				ID:         artifactID(appID, path),
				Kind:       "artifact",
				Path:       a.Path,
				Format:     a.Format,
				Roles:      a.Roles,
				SizeBytes:  a.SizeBytes,
				SHA256:     a.SHA256,
				Source:     a.Source,
				Extraction: a.Extraction,
			}
		}
	}
	var deps []schema.Dependency
	for _, d := range facts.Dependencies {
		declared, lockedIn := "", ""
		if d.DeclaredIn != "" {
			declared = artifactID(appID, d.DeclaredIn)
		}
		if d.LockedIn != "" {
			lockedIn = artifactID(appID, d.LockedIn)
		}
		deps = append(deps, schema.Dependency{
			Name:            d.Name,
			Ecosystem:       d.Ecosystem,
			Spec:            d.Spec,
			Kind:            d.Kind,
			Direct:          d.Direct,
			LockedVersion:   d.LockedVersion,
			LockedIn:        lockedIn,
			ReplacedBy:      d.ReplacedBy,
			DeclaredIn:      declared,
			ProvidesImports: d.ProvidesImports,
			Prov:            d.Prov,
		})
	}
	return arts, deps
}

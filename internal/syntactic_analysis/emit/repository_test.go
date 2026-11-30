package emit

import (
	"testing"

	"github.com/codellm-devkit/codeanalyzer-go/internal/model"
)

// TestEmitRepository_LockedInIsTheLockfileArtifactID (#72): a locked
// dependency points at the go.sum artifact that locked it, by artifact id, as
// declared_in points at its go.mod. An unlocked one has no locked_in.
func TestEmitRepository_LockedInIsTheLockfileArtifactID(t *testing.T) {
	const app = "can://app/app"
	_, deps := emitRepository(app, &model.RepositoryFacts{Dependencies: []model.GoDependency{
		{Name: "github.com/gorilla/mux", LockedVersion: "v1.8.0", LockedIn: "go.sum", DeclaredIn: "go.mod"},
		{Name: "golang.org/x/text", DeclaredIn: "go.mod"},
	}})
	if len(deps) != 2 {
		t.Fatalf("%d dependencies, want 2", len(deps))
	}
	if got, want := deps[0].LockedIn, app+"/artifact/go.sum"; got != want {
		t.Errorf("locked dependency: locked_in = %q, want %q", got, want)
	}
	if deps[1].LockedIn != "" {
		t.Errorf("unlocked dependency: locked_in = %q, want empty", deps[1].LockedIn)
	}
}

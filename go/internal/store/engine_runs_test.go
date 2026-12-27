package store_test

import (
	"path/filepath"
	"testing"

	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/internal/store/storetest"
	"github.com/kiongahq/platform/pkg/api"
)

func TestEngineRuns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "platform.json")
	repo, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	project, err := repo.CreateProject(api.CreateProjectRequest{Name: "Engine runs"}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	storetest.EngineRuns(t, repo, project.ID)

	// The end time and reason survive a restart.
	reopened, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range reopened.Runs() {
		if run.ProjectID == project.ID && run.Status == "failed" && (run.EndedAt == nil || len(run.Logs) < 2) {
			t.Fatalf("closed run lost its end after a restart: %+v", run)
		}
	}
}

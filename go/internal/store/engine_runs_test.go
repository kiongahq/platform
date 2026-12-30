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
	t.Run("step reports", func(t *testing.T) { storetest.StepReports(t, repo, project.ID) })
	t.Run("retry provenance", func(t *testing.T) { storetest.RetryProvenance(t, repo, project.ID) })
	t.Run("cancel", func(t *testing.T) { storetest.CancelRuns(t, repo, project.ID) })

	// The end time and reason survive a restart.
	reopened, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	kept := 0
	for _, run := range reopened.Runs() {
		if run.EndReason != "" {
			kept++
		}
		if run.ProjectID == project.ID && run.Status == "failed" && run.EndReason != "" && (run.EndedAt == nil || len(run.Logs) < 2) {
			t.Fatalf("closed run lost its end after a restart: %+v", run)
		}
	}
	if kept == 0 {
		t.Fatal("no closed run kept its reason after a restart")
	}
}

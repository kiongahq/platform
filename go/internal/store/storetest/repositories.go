package storetest

import (
	"testing"
	"time"

	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// ProjectRepository checks that a repository says when it was saved, whether it
// came with a new project or later, and that a refused one changes nothing.
func ProjectRepository(t *testing.T, repo store.Repository, suffix string) {
	t.Helper()
	const address = "https://github.com/acme/model"
	began := time.Now().Add(-time.Second)
	check := func(id, branch string) time.Time {
		t.Helper()
		project, err := repo.Project(id)
		if err != nil {
			t.Fatal(err)
		}
		saved := project.Repository
		if saved == nil || saved.URL != address || saved.Provider != "github" || saved.DefaultBranch != branch {
			t.Fatalf("stored repository: %+v", saved)
		}
		if saved.SyncedAt == nil || saved.SyncedAt.Before(began) || saved.SyncedAt.After(time.Now().Add(time.Second)) {
			t.Fatalf("saved at %v", saved.SyncedAt)
		}
		return *saved.SyncedAt
	}
	created, err := repo.CreateProject(api.CreateProjectRequest{Name: "Repository " + suffix, Template: "blank", RepositoryURL: address}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	first := check(created.ID, "main")
	if _, err := repo.SetProjectRepository(created.ID, api.SetProjectRepositoryRequest{URL: "https://github.com/acme"}, "tester"); err == nil {
		t.Fatal("an owner was accepted as a repository")
	}
	if again := check(created.ID, "main"); !again.Equal(first) {
		t.Fatalf("a refused repository changed the time from %v to %v", first, again)
	}
	// The clock can be coarse, and a store can keep less than it shows.
	for time.Since(first) < time.Millisecond {
		time.Sleep(time.Millisecond)
	}
	if _, err := repo.SetProjectRepository(created.ID, api.SetProjectRepositoryRequest{URL: address, DefaultBranch: "dev"}, "tester"); err != nil {
		t.Fatal(err)
	}
	if later := check(created.ID, "dev"); !later.After(first) {
		t.Fatalf("saved again at %v, first at %v", later, first)
	}
}

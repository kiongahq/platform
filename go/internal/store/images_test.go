package store

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiongahq/platform/pkg/api"
)

func savedImage(t *testing.T, docs Documents) api.Image {
	t.Helper()
	image, err := SaveImage(docs, api.ImageRequest{Name: "trainer", ProjectID: "prj-1", InlineDockerfile: "FROM a\n"}, true, "ada")
	if err != nil {
		t.Fatal(err)
	}
	return image
}

func observed(build api.ImageBuild, status, image string) []api.ImageBuild {
	build.Status, build.Image = status, image
	return []api.ImageBuild{build}
}

func TestImageRecordKeepsItsIdentityAndHistory(t *testing.T) {
	repo := New()
	image := savedImage(t, repo)
	if _, err := SaveImage(repo, api.ImageRequest{Name: "trainer", ProjectID: "prj-1"}, true, "bob"); !errors.Is(err, ErrConflict) {
		t.Fatalf("second create: %v", err)
	}
	if _, err := SaveImage(repo, api.ImageRequest{Name: "absent", ProjectID: "prj-1"}, false, "bob"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update of nothing: %v", err)
	}
	if _, err := StartImageBuild(repo, image.ID, "trainer-b1", "ada"); err != nil {
		t.Fatal(err)
	}
	updated, err := SaveImage(repo, api.ImageRequest{Name: "trainer", ProjectID: "prj-1", Source: &api.ApplicationSource{Git: "https://github.com/a/b.git"}}, false, "bob")
	if err != nil || updated.CreatedBy != "ada" || updated.UpdatedBy != "bob" || len(updated.Builds) != 1 || updated.InlineDockerfile != "" || updated.Builds[0].Source != nil {
		t.Fatalf("updated: %+v %v", updated, err)
	}
}

func TestImageBeingDeletedTakesNoBuild(t *testing.T) {
	repo := New()
	image := savedImage(t, repo)
	if _, err := BeginImageDelete(repo, api.Image{ID: "absent"}, "bob"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete of nothing: %v", err)
	}
	for range 2 { // a second attempt goes on
		if _, err := BeginImageDelete(repo, image, "bob"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := StartImageBuild(repo, image.ID, "trainer-b1", "ada"); !errors.Is(err, ErrImageDeleting) {
		t.Fatalf("start: %v", err)
	}
	if current, err := GetImage(repo, image.ID); err != nil || !current.Deleting || len(current.Builds) != 0 {
		t.Fatalf("image: %+v %v", current, err)
	}
}

func TestDeleteImageLeavesANewOneOfThatNameAlone(t *testing.T) {
	repo := New()
	old := savedImage(t, repo)
	if err := DeleteImage(repo, old, "bob"); err != nil {
		t.Fatal(err)
	}
	fresh := savedImage(t, repo)
	if fresh.ID != old.ID {
		t.Fatalf("one name, two IDs: %s %s", old.ID, fresh.ID)
	}
	if err := DeleteImage(repo, old, "bob"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete of the old one: %v", err)
	}
	if _, err := BeginImageDelete(repo, old, "bob"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("mark of the old one: %v", err)
	}
	if current, err := GetImage(repo, old.ID); err != nil || !SameImage(current, fresh) || current.Deleting {
		t.Fatalf("the new one: %+v %v", current, err)
	}
}

func TestOneUnfinishedBuildPerImage(t *testing.T) {
	repo := New()
	image := savedImage(t, repo)
	var started, refused atomic.Int32
	var wait sync.WaitGroup
	for i := range 20 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			switch _, err := StartImageBuild(repo, image.ID, "trainer-"+string(rune('a'+i)), "ada"); {
			case err == nil:
				started.Add(1)
			case errors.Is(err, ErrImageBuildActive):
				refused.Add(1)
			default:
				t.Error(err)
			}
		}()
	}
	wait.Wait()
	if started.Load() != 1 || refused.Load() != 19 {
		t.Fatalf("started %d, refused %d", started.Load(), refused.Load())
	}
	current, err := GetImage(repo, image.ID)
	if err != nil || current.BuildCount != 1 || len(current.Builds) != 1 {
		t.Fatalf("image: %+v %v", current, err)
	}
}

func TestFinishedImageBuildNeverChanges(t *testing.T) {
	repo := New()
	image := savedImage(t, repo)
	first, second := "r/x@sha256:"+strings.Repeat("a", 64), "r/x@sha256:"+strings.Repeat("b", 64)
	started, err := StartImageBuild(repo, image.ID, "trainer-1", "ada")
	if err != nil {
		t.Fatal(err)
	}
	build := started.Builds[0]
	done, err := RecordImageBuilds(repo, image.ID, observed(build, api.ImageBuildSucceeded, first))
	if err != nil || done.LatestImage != first || !slices.Equal(done.Repositories, []string{"r/x"}) {
		t.Fatalf("succeeded: %+v %v", done, err)
	}
	// A slower reader still has the running state, or a cancel arrives late.
	for _, late := range [][]api.ImageBuild{observed(build, api.ImageBuildRunning, ""), observed(build, api.ImageBuildCancelled, "")} {
		if after, err := RecordImageBuilds(repo, image.ID, late); err != nil && !errors.Is(err, ErrSkipWrite) || after.Builds[0].Status != api.ImageBuildSucceeded || after.LatestImage != first {
			t.Fatalf("after a late reader: %+v %v", after, err)
		}
	}
	if _, err := RequestImageBuildCancel(repo, image.ID, build.ID, "ada"); !errors.Is(err, ErrImageBuildFinished) {
		t.Fatalf("cancel of a finished build: %v", err)
	}
	// A failed build leaves the last good address in place.
	started, _ = StartImageBuild(repo, image.ID, "trainer-2", "ada")
	failed, err := RecordImageBuilds(repo, image.ID, observed(started.Builds[0], api.ImageBuildFailed, ""))
	if err != nil || failed.LatestImage != first {
		t.Fatalf("failed: %+v %v", failed, err)
	}
	started, _ = StartImageBuild(repo, image.ID, "trainer-3", "ada")
	again, err := RecordImageBuilds(repo, image.ID, observed(started.Builds[0], api.ImageBuildSucceeded, second))
	if err != nil || again.LatestImage != second || len(again.Repositories) != 1 {
		t.Fatalf("again: %+v %v", again, err)
	}
}

func TestImageHistoryIsBoundedAndNumbersGoOn(t *testing.T) {
	repo := New()
	image := savedImage(t, repo)
	for i := range api.MaxImageBuildHistory + 5 {
		started, err := StartImageBuild(repo, image.ID, "trainer-"+strings.Repeat("x", i+1), "ada")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := RecordImageBuilds(repo, image.ID, observed(started.Builds[0], api.ImageBuildFailed, "")); err != nil {
			t.Fatal(err)
		}
	}
	current, err := GetImage(repo, image.ID)
	if err != nil || len(current.Builds) != api.MaxImageBuildHistory || current.Builds[0].Number != api.MaxImageBuildHistory+5 {
		t.Fatalf("history: %d builds, newest %d, %v", len(current.Builds), current.Builds[0].Number, err)
	}
}

func TestImageChangesAreAuditedAndBookkeepingIsNot(t *testing.T) {
	repo := New()
	image := savedImage(t, repo)
	request := api.ImageRequest{Name: "trainer", ProjectID: "prj-1", InlineDockerfile: "FROM b\n"}
	if _, err := SaveImage(repo, request, false, "bob"); err != nil {
		t.Fatal(err)
	}
	started, err := StartImageBuild(repo, image.ID, "trainer-1", "ada")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	running := observed(started.Builds[0], api.ImageBuildRunning, "")
	running[0].StartedAt = &now
	for range 2 {
		if _, err := RecordImageBuilds(repo, image.ID, running); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if after, err := RequestImageBuildCancel(repo, image.ID, "trainer-1", "bob"); err != nil || !after.Builds[0].CancelRequested {
			t.Fatalf("cancel: %+v %v", after, err)
		}
	}
	if err := DeleteImage(repo, image, "bob"); err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, event := range repo.Audit() {
		if strings.HasPrefix(event.Action, "image.") || event.Action == "" {
			counts[event.Action+" by "+event.Actor]++
		}
	}
	want := map[string]int{"image.created by ada": 1, "image.updated by bob": 1, "image.build_started by ada": 1, "image.build_cancel_requested by bob": 1, "image.deleted by bob": 1}
	if len(counts) != len(want) {
		t.Fatalf("audit: %v", counts)
	}
	for action, count := range want {
		if counts[action] != count {
			t.Errorf("%s: %d records", action, counts[action])
		}
	}
}

// Whether a build arrived and whether it was given up are decided by its record,
// so that a start and somebody who looks for the build cannot both be right.
func TestImageBuildArrivesOrIsLost(t *testing.T) {
	repo := New()
	image := savedImage(t, repo)
	start := func(id string) api.ImageBuild {
		t.Helper()
		started, err := StartImageBuild(repo, image.ID, id, "ada")
		if err != nil {
			t.Fatal(err)
		}
		return started.Builds[0]
	}
	missing := func(build api.ImageBuild) api.ImageBuild {
		build.Status, build.Message = api.ImageBuildFailed, api.ImageBuildLost
		return build
	}
	record := func(build api.ImageBuild) api.ImageBuild {
		t.Helper()
		after, err := RecordImageBuilds(repo, image.ID, []api.ImageBuild{build})
		if err != nil {
			t.Fatal(err)
		}
		return after.Builds[0]
	}

	first := start("trainer-1")
	if build, err := ConfirmImageBuild(repo, image.ID, first.ID, false); err != nil || build.Arrived {
		t.Fatalf("nobody knows whether it arrived: %+v, %v", build, err)
	}
	if after := record(missing(first)); !after.Lost() {
		t.Fatalf("not given up: %+v", after)
	}
	if _, err := ConfirmImageBuild(repo, image.ID, first.ID, true); err != ErrImageBuildLost {
		t.Fatalf("arrived after it was given up: %v", err)
	}

	second := start("trainer-2")
	arrived, err := ConfirmImageBuild(repo, image.ID, second.ID, true)
	if err != nil || !arrived.Arrived {
		t.Fatalf("%+v, %v", arrived, err)
	}
	if after := record(missing(second)); after.Finished() || !after.Arrived {
		t.Fatalf("given up by somebody who did not know: %+v", after)
	}
	if after := record(missing(arrived)); !after.Lost() {
		t.Fatalf("it is gone: %+v", after)
	}

	seen := start("trainer-3")
	seen.Arrived = true
	if after := record(seen); !after.Arrived {
		t.Fatalf("somebody saw it: %+v", after)
	}
	if _, err := ConfirmImageBuild(repo, image.ID, "trainer-9", true); err != ErrNotFound {
		t.Errorf("a build without a record: %v", err)
	}
	if _, err := BeginImageDelete(repo, image, "bob"); err != nil {
		t.Fatal(err)
	}
	if _, err := ConfirmImageBuild(repo, image.ID, seen.ID, true); err != ErrNotFound {
		t.Errorf("the image is being deleted: %v", err)
	}
}

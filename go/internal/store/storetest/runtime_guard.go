package storetest

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// RuntimeGuard checks that a repository refuses to change the active runtime
// while a pipeline is queued or running, in the same step as the write, and
// that writes which leave the runtime as it is are not refused. The
// repository must hold no runs when it is called.
func RuntimeGuard(t *testing.T, repository store.Repository) {
	t.Helper()
	suffix := fmt.Sprint(time.Now().UnixNano())
	find := func(id string) api.Connection {
		t.Helper()
		for _, item := range repository.Connections() {
			if item.ID == id {
				return item
			}
		}
		t.Fatalf("connection %s not found", id)
		return api.Connection{}
	}
	request := func(name, endpoint string) api.CreateConnectionRequest {
		return api.CreateConnectionRequest{Name: name + "-" + suffix, Type: "prefect", Endpoint: endpoint, SecretRef: "none"}
	}
	project, err := repository.CreateProject(api.CreateProjectRequest{Name: "Runtime guard " + suffix})
	if err != nil {
		t.Fatal(err)
	}
	current, err := repository.CreateConnection(request("current", "http://prefect-a:4200/api"), "admin")
	if err != nil {
		t.Fatal(err)
	}
	if current, err = repository.ActivateConnection(current, "admin"); err != nil {
		t.Fatalf("activation with no run in flight: %v", err)
	}
	candidate, err := repository.CreateConnection(request("candidate", "http://prefect-b:4200/api"), "admin")
	if err != nil {
		t.Fatal(err)
	}
	unchanged := func(reason string) {
		t.Helper()
		if got := find(current.ID); got.Endpoint != current.Endpoint || got.ActivatedAt == nil || !got.ActivatedAt.Equal(*current.ActivatedAt) {
			t.Fatalf("%s changed the active runtime: %+v", reason, got)
		}
		if got := find(candidate.ID); got.ActivatedAt != nil {
			t.Fatalf("%s activated another runtime: %+v", reason, got)
		}
	}
	refused := func(reason string) {
		t.Helper()
		if _, err := repository.ActivateConnection(candidate, "admin"); !errors.Is(err, store.ErrRunsActive) {
			t.Fatalf("activation %s: %v", reason, err)
		}
		unchanged("an activation " + reason)
		moved := request("current", "http://prefect-c:4200/api")
		if _, err := repository.UpdateConnection(current.ID, store.ConnectionVersion(find(current.ID)), moved, true, "admin"); !errors.Is(err, store.ErrRunsActive) {
			t.Fatalf("verified address change %s: %v", reason, err)
		}
		unchanged("an address change " + reason)
	}

	run, err := repository.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: project.ID, Name: "train"}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	refused("under a queued run")

	// Writes that leave the runtime as it is are not held up by a run.
	renamed := request("current-renamed", current.Endpoint)
	if got, err := repository.UpdateConnection(current.ID, store.ConnectionVersion(find(current.ID)), renamed, false, "admin"); err != nil || got.ActivatedAt == nil {
		t.Fatalf("rename of the active runtime under a run: %+v %v", got, err)
	}
	if got, err := repository.UpdateConnection(candidate.ID, store.ConnectionVersion(candidate), request("candidate", "http://prefect-d:4200/api"), false, "admin"); err != nil || got.Status != "pending" {
		t.Fatalf("change of an inactive connection under a run: %+v %v", got, err)
	}
	candidate = find(candidate.ID)
	if _, err := repository.RecordConnectionCheck(find(current.ID), "healthy", "Connection succeeded", "admin"); err != nil {
		t.Fatalf("check of the active runtime under a run: %v", err)
	}

	// A running run holds the runtime as a queued one does.
	if _, err := repository.UpdateRunStep(run.ID, api.UpdateRunStepRequest{Step: "validate-data", Status: "running"}, "system"); err != nil {
		t.Fatal(err)
	}
	if got, _ := repository.Run(run.ID); got.Status != "running" {
		t.Fatalf("run status: %s", got.Status)
	}
	refused("under a running run")

	// A finished run releases it; a retry holds it again.
	if _, err := repository.CancelRun(run.ID, "admin", "admin"); err != nil {
		t.Fatal(err)
	}
	retry, err := repository.RetryRun(run.ID, "admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	refused("under a retried run")
	if _, err := repository.CancelRun(retry.ID, "admin", "admin"); err != nil {
		t.Fatal(err)
	}
	activated, err := repository.ActivateConnection(candidate, "admin")
	if err != nil || activated.ActivatedAt == nil {
		t.Fatalf("activation once no run is in flight: %+v %v", activated, err)
	}
}

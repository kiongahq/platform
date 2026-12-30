package store

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/kiongahq/platform/pkg/api"
)

// A submission reads the project and the flow again and then writes in a
// transaction. Whichever statement fails, the run may well be allowed, so the
// answer is never "not found" and never only the database's own words.
func TestPostgresSubmissionReportsLostStorage(t *testing.T) {
	const flow = `{"id":"flow-1","project_id":"prj-a","name":"nightly","execution_mode":"prefect","jobs":[{"name":"a","kind":"container","image":"busybox"}]}`
	request := api.SubmitPipelineRequest{ProjectID: "prj-a", DefinitionID: "flow-1"}
	submit := func(broken int) (int, error) {
		count := 0
		db, _ := newScriptedPostgres(t, func(sql string) ([]string, string) {
			if count++; count == broken {
				return nil, "the database system is shutting down"
			}
			switch {
			case strings.HasPrefix(sql, "SELECT EXISTS"):
				return []string{"true"}, ""
			case strings.HasPrefix(sql, "SELECT payload"):
				return []string{flow}, ""
			}
			return nil, ""
		})
		_, err := db.SubmitPipeline(request, "eve")
		return count, err
	}
	statements, err := submit(0)
	if err != nil || statements < 6 {
		t.Fatalf("%d statements, %v", statements, err)
	}
	for broken := 1; broken <= statements; broken++ {
		if _, err := submit(broken); !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrNotFound) {
			t.Errorf("statement %d failed: %v; want ErrUnavailable", broken, err)
		}
	}
	// What is really not there stays "not found".
	for name, answers := range map[string][2]string{"project": {"false", flow}, "flow": {"true", ""}, "flow of another project": {"true", strings.Replace(flow, "prj-a", "prj-b", 1)}} {
		db, _ := newScriptedPostgres(t, func(sql string) ([]string, string) {
			if strings.HasPrefix(sql, "SELECT EXISTS") {
				return []string{answers[0]}, ""
			}
			if answers[1] == "" {
				return nil, ""
			}
			return []string{answers[1]}, ""
		})
		if _, err := db.SubmitPipeline(request, "eve"); err != ErrNotFound {
			t.Errorf("missing %s: %v; want ErrNotFound", name, err)
		}
	}
}

func TestPostgresLookupsReportLostStorage(t *testing.T) {
	for name, answer := range map[string]func(string) ([]string, string){
		"a failed query":   func(string) ([]string, string) { return nil, "the database system is shutting down" },
		"a damaged record": func(string) ([]string, string) { return []string{`{"id":2,"subject":2,"name":2}`}, "" },
	} {
		db, _ := newScriptedPostgres(t, answer)
		reads := map[string]func() error{
			"access":   func() error { _, err := db.AccessFor("eve"); return err },
			"run":      func() error { _, err := db.Run("run-1"); return err },
			"flow":     func() error { _, err := db.PipelineDefinition("flow-1"); return err },
			"function": func() error { _, err := db.Function("score"); return err },
		}
		if name == "a failed query" {
			reads["document"] = func() error { _, err := db.GetDocument("kind", "id"); return err }
		}
		for what, read := range reads {
			if err := read(); !errors.Is(err, ErrUnavailable) {
				t.Errorf("%s: %s", fmt.Sprintf("%s after %s", what, name), err)
			} else if errors.Is(err, ErrDamaged) != (name == "a damaged record") {
				t.Errorf("%s after %s: %v; ErrDamaged is for a record that was read", what, name, err)
			}
		}
	}
}

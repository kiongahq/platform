package policy

import (
	"slices"
	"testing"
)

func TestNewlyDeniedFindsWildcardDeniesThatNowMatchResourceActions(t *testing.T) {
	policies := []Policy{
		{ID: "everything", Name: "Freeze all", Statements: []Statement{{Sid: "All", Effect: Deny, Actions: []string{"*"}, Resources: []string{"*"}}}},
		{ID: "one-project", Name: "Project X", Statements: []Statement{{Effect: Deny, Actions: []string{"*"}, Resources: []string{"kionga:project/prj-x/*"}}}},
		{ID: "pipelines-only", Name: "Pipelines", Statements: []Statement{{Effect: Deny, Actions: []string{"pipeline:*"}, Resources: []string{"*"}}}},
		{ID: "other-resources", Name: "Pipeline resources", Statements: []Statement{{Effect: Deny, Actions: []string{"*"}, Resources: []string{"kionga:project/*/pipeline/*"}}}},
		{ID: "allow", Name: "Allow all", Statements: []Statement{{Effect: Allow, Actions: []string{"*"}, Resources: []string{"*"}}}},
		{ID: "storage", Name: "Bucket", Statements: []Statement{{Effect: Deny, Actions: []string{"storage:*"}, Resources: []string{"kionga:storage/bucket/raw"}}}},
		{ID: "nightly", Name: "Nightly", Statements: []Statement{{Effect: Deny, Actions: []string{"*"}, Resources: []string{"kionga:*"}, Conditions: &Conditions{UTCHours: &HourWindow{Start: 0, End: 6}}}}},
		{ID: "capitalized", Name: "Hand edited", Statements: []Statement{{Effect: "Deny", Actions: []string{"function:*"}, Resources: []string{"*"}}}},
		{ID: "features", Name: "Features", Statements: []Statement{{Effect: Deny, Actions: []string{"feature:Read"}, Resources: []string{"kionga:feature/pii"}}}},
		{ID: "models", Name: "Models", Statements: []Statement{{Effect: Deny, Actions: []string{"model:*"}, Resources: []string{"kionga:project/prj-x/model/*"}}}},
	}
	got := map[string]UpgradeFinding{}
	for _, finding := range NewlyDenied(policies) {
		got[finding.PolicyID] = finding
	}
	for _, id := range []string{"pipelines-only", "other-resources", "allow"} {
		if _, ok := got[id]; ok {
			t.Errorf("%s does not deny a resource action but was reported", id)
		}
	}
	if len(got["everything"].Actions) != len(ResourceActions()) || got["everything"].Sid != "All" {
		t.Errorf("a global deny matches every resource action: %+v", got["everything"])
	}
	if actions := got["one-project"].Actions; slices.Contains(actions, StorageRead) || slices.Contains(actions, CatalogRead) || !slices.Contains(actions, FunctionInvoke) {
		t.Errorf("a project deny matches model, agent and function actions only: %v", actions)
	}
	if actions := got["storage"].Actions; !slices.Equal(actions, []string{StorageList, StorageRead}) {
		t.Errorf("storage deny: %v", actions)
	}
	if !got["nightly"].Conditional || len(got["nightly"].Actions) != len(ResourceActions()) {
		t.Errorf("conditional deny: %+v", got["nightly"])
	}
	if actions := got["capitalized"].Actions; len(actions) != 4 {
		t.Errorf("a hand-edited \"Deny\" still denies: %v", actions)
	}
	if actions := got["features"].Actions; !slices.Equal(actions, []string{FeatureRead}) {
		t.Errorf("a feature read deny now also filters the catalog: %v", actions)
	}
	if actions := got["models"].Actions; len(actions) != 5 || !slices.Contains(actions, ModelPredict) {
		t.Errorf("models deny: %v", actions)
	}
}

// Every resource action registered in the catalog must be checked, or a new
// action could ship without the upgrade check knowing about it.
func TestResourceActionsCoverTheCatalogNamespaces(t *testing.T) {
	covered := ResourceActions()
	for _, item := range Catalog() {
		for _, namespace := range []string{"model:", "agent:", "function:", "storage:", "catalog:"} {
			if len(item.Action) > len(namespace) && item.Action[:len(namespace)] == namespace && !slices.Contains(covered, item.Action) {
				t.Errorf("catalog action %s is not covered by the upgrade check", item.Action)
			}
		}
	}
	if len(covered) != 17 || !slices.Contains(covered, FeatureRead) {
		t.Errorf("expected 16 resource actions and feature:Read, got %v", covered)
	}
}

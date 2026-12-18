package policy

import (
	"slices"
	"strings"
)

// resourceActionTemplates are the actions the gateway enforces on models,
// agents, functions, storage and discovery, with the resource shape each one
// is checked against. A "*" segment stands for any ID. Installations created
// before these actions existed may hold deny statements whose wildcards now
// match them.
var resourceActionTemplates = []struct {
	Action   string
	Resource string
}{
	{ModelRead, "kionga:project/*/model/*"},
	{ModelRegister, "kionga:project/*/model/*"},
	{ModelPromote, "kionga:project/*/model/*"},
	{ModelDeploy, "kionga:project/*/model/*"},
	{ModelPredict, "kionga:project/*/model/*"},
	{AgentRead, "kionga:project/*/agent/*"},
	{AgentDeploy, "kionga:project/*/agent/*"},
	{AgentTraffic, "kionga:project/*/agent/*"},
	{AgentInvoke, "kionga:project/*/agent/*"},
	{FunctionRead, "kionga:project/*/function/*"},
	{FunctionDeploy, "kionga:project/*/function/*"},
	{FunctionInvoke, "kionga:project/*/function/*"},
	{FunctionDelete, "kionga:project/*/function/*"},
	{StorageList, "kionga:storage/bucket/*"},
	{StorageRead, "kionga:storage/bucket/*"},
	{CatalogRead, "kionga:catalog/*/*"},
	// Not new, but a feature read denial now also hides the feature from
	// catalog discovery, so existing feature denies change what users see.
	{FeatureRead, "kionga:feature/*"},
}

// ResourceActions lists the actions covered by NewlyDenied: the 16 resource
// actions plus feature:Read, whose denials now also filter the catalog.
func ResourceActions() []string {
	out := make([]string, 0, len(resourceActionTemplates))
	for _, item := range resourceActionTemplates {
		out = append(out, item.Action)
	}
	return out
}

// UpgradeFinding is one deny statement that can match resource actions.
type UpgradeFinding struct {
	PolicyID    string   `json:"policy_id"`
	PolicyName  string   `json:"policy_name"`
	Sid         string   `json:"sid,omitempty"`
	Actions     []string `json:"newly_denied_actions"`
	Resources   []string `json:"resources"`
	Conditional bool     `json:"conditional"`
}

// NewlyDenied returns every deny statement whose action and resource
// patterns can both match a resource action. Run it on the policies of an
// installation before upgrading: each finding denies something that was not
// governed before. A conditional statement only applies when its conditions
// hold. Allow statements never restrict, so they are not reported.
func NewlyDenied(policies []Policy) []UpgradeFinding {
	var findings []UpgradeFinding
	for _, p := range policies {
		for _, statement := range p.Statements {
			if normalizeEffect(statement.Effect) != Deny {
				continue
			}
			var actions []string
			for _, item := range resourceActionTemplates {
				matchesAction := slices.ContainsFunc(statement.Actions, func(pattern string) bool { return MatchAction(pattern, item.Action) })
				matchesResource := slices.ContainsFunc(statement.Resources, func(pattern string) bool { return resourcesOverlap(pattern, item.Resource) })
				if matchesAction && matchesResource {
					actions = append(actions, item.Action)
				}
			}
			if len(actions) > 0 {
				findings = append(findings, UpgradeFinding{
					PolicyID: p.ID, PolicyName: p.Name, Sid: statement.Sid, Actions: actions,
					Resources: slices.Clone(statement.Resources), Conditional: !statement.Conditions.empty(),
				})
			}
		}
	}
	return findings
}

// resourcesOverlap reports whether some resource matches both a policy
// pattern and a template whose "*" segments stand for any single ID. It
// follows MatchResource: a final "*" in the pattern covers one or more
// remaining segments.
func resourcesOverlap(pattern, template string) bool {
	if pattern == "*" {
		return true
	}
	if !strings.HasPrefix(pattern, ResourcePrefix) {
		return false
	}
	ps := strings.Split(strings.TrimPrefix(pattern, ResourcePrefix), "/")
	ts := strings.Split(strings.TrimPrefix(template, ResourcePrefix), "/")
	for i, segment := range ps {
		if i == len(ps)-1 && segment == "*" {
			return len(ts) >= len(ps)
		}
		if i >= len(ts) || (segment != "*" && ts[i] != "*" && segment != ts[i]) {
			return false
		}
	}
	return len(ps) == len(ts)
}

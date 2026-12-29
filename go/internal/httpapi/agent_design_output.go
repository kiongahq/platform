package httpapi

import (
	"encoding/json"
	"slices"
	"strings"
)

// outputRequirement is an explicit rule for a design's final reply. Prompts
// ask a model for a format but cannot enforce it, so the gateway checks the
// reply of every full playground, version and evaluation run and fails the
// run when the rule is broken. Deployed agents do not check it: the artifact
// contract has no field for it, so it is left out of what is deployed.
type outputRequirement struct {
	Format string `json:"format"` // "json": exactly one JSON object
	// RequiredKeys must be present at the top level; a null value counts.
	RequiredKeys []string `json:"required_keys,omitempty"`
}

const (
	maxOutputKeys     = 20
	maxOutputKeyRunes = 80
)

// normalized drops an empty rule, so "any text" is always stored as nothing.
func (o *outputRequirement) normalized() *outputRequirement {
	if o == nil || (o.Format == "" && len(o.RequiredKeys) == 0) {
		return nil
	}
	return o
}

func (o *outputRequirement) issues() []string {
	if o == nil {
		return nil
	}
	if o.Format != "json" {
		return []string{"The required output format must be json, or left out for any text."}
	}
	if len(o.RequiredKeys) > maxOutputKeys {
		return []string{"The required output can name at most 20 keys."}
	}
	seen := map[string]bool{}
	for _, key := range o.RequiredKeys {
		if key == "" || key != strings.TrimSpace(key) || len([]rune(key)) > maxOutputKeyRunes || seen[key] {
			return []string{"Required output keys must be different names of 1–80 characters."}
		}
		seen[key] = true
	}
	return nil
}

// check returns why a reply breaks the rule, or "".
func (o *outputRequirement) check(reply string) string {
	if o == nil {
		return ""
	}
	var object map[string]json.RawMessage
	if json.Unmarshal([]byte(reply), &object) != nil || object == nil {
		return "The agent replied, but the reply is not the required JSON object."
	}
	missing := []string{}
	for _, key := range o.RequiredKeys {
		if _, ok := object[key]; !ok {
			missing = append(missing, key)
		}
	}
	if len(missing) > 0 {
		return "The agent replied, but the JSON is missing required keys: " + strings.Join(missing, ", ") + "."
	}
	return ""
}

// equal ignores the order of the keys.
func (o *outputRequirement) equal(other *outputRequirement) bool {
	if o == nil || other == nil {
		return o == other
	}
	return o.Format == other.Format && slices.Equal(slices.Sorted(slices.Values(o.RequiredKeys)), slices.Sorted(slices.Values(other.RequiredKeys)))
}

// outputAt returns the rule saved with a revision; 0 means the current one.
func (d agentDesign) outputAt(revision int) *outputRequirement {
	if revision != 0 && revision != d.Revision {
		for _, old := range d.History {
			if old.Revision == revision {
				return old.Output
			}
		}
	}
	return d.Output
}

// templateOutputs are the rules of starters whose prompt asks for a format.
// Template graphs come from the contracts repository, which has no place for
// a rule about the reply.
var templateOutputs = map[string]*outputRequirement{
	"structured-extraction": {Format: "json", RequiredKeys: []string{"name", "order_number", "action"}},
}

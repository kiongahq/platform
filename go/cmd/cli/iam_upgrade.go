package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"

	"github.com/kiongahq/platform/internal/policy"
)

// iamUpgradeCheck lists the deny statements on a running gateway that will
// also deny model, agent, function, storage or catalog actions once the
// gateway enforces them. Run it against the installation before upgrading.
// With a file argument it reads a saved GET /api/v1/admin/iam/policies
// response instead. Exit code 0 means nothing new is denied, 3 means review
// the findings, 1 means the check could not run.
func iamUpgradeCheck(client *http.Client, base string, args []string, stdout, stderr io.Writer) int {
	get := func(path string) ([]byte, error) {
		request, err := http.NewRequest(http.MethodGet, base+path, nil) // #nosec G704 -- the CLI calls the gateway its user configured
		if err != nil {
			return nil, err
		}
		if token := os.Getenv("KIONGA_TOKEN"); token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		response, err := client.Do(request) // #nosec G704 -- the CLI calls the gateway its user configured
		if err != nil {
			return nil, err
		}
		defer response.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(response.Body, 32<<20))
		if err == nil && response.StatusCode != http.StatusOK {
			err = fmt.Errorf("GET %s returned %d: %s", path, response.StatusCode, raw)
		}
		return raw, err
	}
	var policiesRaw []byte
	var err error
	if len(args) == 1 {
		policiesRaw, err = os.ReadFile(args[0]) // #nosec G703 -- the CLI reads a file its user named
	} else {
		policiesRaw, err = get("/api/v1/admin/iam/policies")
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	var policies struct {
		Items []policy.Policy `json:"items"`
	}
	if err := json.Unmarshal(policiesRaw, &policies); err != nil {
		fmt.Fprintln(stderr, "could not read policies:", err)
		return 1
	}
	type attachment struct {
		PolicyID      string `json:"policy_id"`
		PrincipalType string `json:"principal_type"`
		PrincipalID   string `json:"principal_id"`
	}
	attached := map[string][]string{}
	if len(args) == 0 {
		raw, err := get("/api/v1/admin/iam/attachments")
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		var attachments struct {
			Items []attachment `json:"items"`
		}
		if err := json.Unmarshal(raw, &attachments); err != nil {
			fmt.Fprintln(stderr, "could not read attachments:", err)
			return 1
		}
		for _, item := range attachments.Items {
			attached[item.PolicyID] = append(attached[item.PolicyID], item.PrincipalType+":"+item.PrincipalID)
		}
	}
	type report struct {
		policy.UpgradeFinding
		AttachedTo []string `json:"attached_to,omitempty"`
	}
	findings := []report{}
	for _, finding := range policy.NewlyDenied(policies.Items) {
		findings = append(findings, report{UpgradeFinding: finding, AttachedTo: attached[finding.PolicyID]})
	}
	out, _ := json.MarshalIndent(map[string]any{"checked_policies": len(policies.Items), "checked_actions": policy.ResourceActions(), "findings": findings}, "", "  ")
	fmt.Fprintln(stdout, string(out))
	if len(findings) > 0 {
		fmt.Fprintf(stderr, "%d deny statement(s) will also deny the actions listed. Narrow them or accept the new denials before upgrading.\n", len(findings))
		return 3
	}
	return 0
}

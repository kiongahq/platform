package httpapi

import (
	"errors"
	"net/http"
)

// workspaceSetup is what a person may read of a workspace that is not set up.
type workspaceSetup struct {
	Message string   `json:"message"`
	Steps   []string `json:"steps"`
}

// workspaceNotSetUp is the error of workspaceTarget when nobody has set the
// workspace up on this install. Every other error of it is a refusal or a fault
// of a workspace that is set up. summary fits where there is room for one line.
type workspaceNotSetUp struct {
	setup   workspaceSetup
	summary string
}

func (e *workspaceNotSetUp) Error() string { return e.summary }

func newWorkspaceNotSetUp(r *http.Request, message, detail, short string, steps []string) error {
	message, steps = setupGuidance(r, message, detail, steps)
	next := "Ask an administrator to set it up"
	if managesConnections(principal(r)) {
		next = short
	}
	return &workspaceNotSetUp{setup: workspaceSetup{Message: message, Steps: steps}, summary: "This workspace is not set up. " + next}
}

func workspaceName(kind string) string {
	if kind == "langflow" {
		return "The Langflow canvas"
	}
	return workspaceDisplayName(kind)
}

// workspaceWithoutUpstream: the gateway has no address for this workspace.
func workspaceWithoutUpstream(r *http.Request, kind, key string) error {
	name := workspaceName(kind)
	message := name + " is not set up on this install."
	detail := key + " is not set on the gateway."
	if kubernetesMode() {
		return newWorkspaceNotSetUp(r, message, "KIONGA_WORKSPACE_NAMESPACE is not set on the gateway.", "Set KIONGA_WORKSPACE_NAMESPACE on the gateway", []string{
			"Set KIONGA_WORKSPACE_NAMESPACE on the gateway to the namespace that holds the KiongaWorkspace resources, then restart the gateway.",
		})
	}
	command := map[string]string{"workbench": "local-up", "ide": "ide-up", "langflow": "langflow-up"}[kind]
	return newWorkspaceNotSetUp(r, message, detail, "Set "+key+" on the gateway to its address, then restart the gateway. The Kionga Compose stack sets it for you", []string{
		"With the Compose stack, run make -C deploy " + command + " from the folder that holds your copy of the deploy repository. The stack sets " + key + " for its own gateway.",
		"If the gateway runs outside that stack, set " + key + " on it to an address of the workspace that the gateway can reach, then restart the gateway.",
	})
}

// workspaceWithoutIsolation: a production gateway opens workspaces only on host
// names of their own, and has no domain for them.
func workspaceWithoutIsolation(r *http.Request) error {
	return newWorkspaceNotSetUp(r, "Workspaces are not set up on this install. In production, each workspace opens on a host name of its own.", "KIONGA_WORKSPACE_BASE_DOMAIN is not set on the gateway.", "Set KIONGA_WORKSPACE_BASE_DOMAIN on the gateway", []string{
		"Workspaces need Kubernetes. Set KIONGA_WORKSPACE_NAMESPACE on the gateway to the namespace that holds the KiongaWorkspace resources.",
		"Set KIONGA_WORKSPACE_BASE_DOMAIN on the gateway to a domain that differs from the console host and belongs to the same site, then restart the gateway.",
	})
}

// writeWorkspaceUnavailable answers a request for a workspace that
// workspaceTarget has no destination for.
func writeWorkspaceUnavailable(w http.ResponseWriter, err error) {
	var missing *workspaceNotSetUp
	if errors.As(err, &missing) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "not_configured", "message": missing.setup.Message, "steps": missing.setup.Steps})
		return
	}
	writeError(w, http.StatusServiceUnavailable, "workspace_unavailable", err.Error())
}

// workspaceFault is the readiness message for people who cannot repair the
// install: what is wrong, without the commands and variables of the repair.
func workspaceFault(kind, state string) string {
	if state == workspaceStarting {
		return workspaceName(kind) + " is starting or failing. Try again in a few seconds. If that does not help, ask an administrator."
	}
	return workspaceName(kind) + " does not accept requests from Kionga. Ask an administrator to check it."
}

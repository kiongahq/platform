package httpapi

import (
	"net/http"
	"os"
	"strings"
)

// What runs an agent that is deployed on this install.
const (
	// agentsOnKubernetes: the operator runs each agent in its own containers.
	agentsOnKubernetes = "kubernetes"
	// agentsShared: one runtime, at AGENT_RUNTIME_URL, runs the graph module of
	// every agent. Nothing starts the image an agent names.
	agentsShared = "shared"
	// agentsNotDeployable: nothing would ever run the agent.
	agentsNotDeployable = "none"
)

const agentsNotSetUp = "This install cannot deploy agents. It does not run on Kubernetes, which starts agent containers, and it has no shared agent runtime."

// agentDeploymentSteps tell an administrator how to make agents deployable.
var agentDeploymentSteps = []string{
	"To run each agent in its own container, install Kionga on Kubernetes with the Helm chart.",
	"To try agents on one machine, start the Compose stack with make -C deploy local-up. Its shared agent runtime runs the graph modules it already contains. It does not start your image.",
	"If the gateway runs outside that stack, set AGENT_RUNTIME_URL on the gateway to the address of the shared agent runtime, then restart the gateway.",
}

// agentDeployment tells the console whether Deploy agent can work here, so that
// nobody fills in the form for nothing.
type agentDeployment struct {
	Mode    string   `json:"mode"`
	Message string   `json:"message,omitempty"`
	Steps   []string `json:"steps,omitempty"`
}

// agentDeploymentMode is the one rule behind the agent list and deployAgent.
func agentDeploymentMode() string {
	switch {
	case kubernetesMode():
		return agentsOnKubernetes
	case strings.TrimSpace(os.Getenv("AGENT_RUNTIME_URL")) != "":
		return agentsShared
	}
	return agentsNotDeployable
}

func agentDeployments(r *http.Request) agentDeployment {
	view := agentDeployment{Mode: agentDeploymentMode()}
	switch view.Mode {
	case agentsShared:
		view.Message = "This install starts no container for an agent. Its shared agent runtime runs the graph factory you name. The image, replicas, scaling and resources are recorded but not used."
	case agentsNotDeployable:
		view.Message, view.Steps = setupGuidance(r, agentsNotSetUp, "", agentDeploymentSteps)
	}
	return view
}

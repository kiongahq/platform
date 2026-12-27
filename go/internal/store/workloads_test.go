package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/kiongahq/platform/pkg/api"
)

func TestNamedResourceProfileAppliesCanonicalLimits(t *testing.T) {
	repository := New()
	access, err := repository.UpsertUserAccess("user-1", api.UpsertUserAccessRequest{
		Role: "user", Services: []string{"projects"},
		Compute: api.ComputeGrant{Profile: "team", VCPUs: 99, MemoryGB: 99},
		Storage: api.StorageGrant{SizeGB: 999},
	}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if access.Compute.VCPUs != 4 || access.Compute.MemoryGB != 8 || access.Compute.MaxFunctions != 10 || access.Storage.SizeGB != 100 {
		t.Fatalf("team profile was not canonical: %#v", access)
	}
}

func TestProjectRepositoryRejectsEmbeddedCredentials(t *testing.T) {
	repository := New()
	if _, err := repository.SetProjectRepository("prj-demo", api.SetProjectRepositoryRequest{URL: "https://token@github.com/acme/model.git"}, "user"); err == nil {
		t.Fatal("expected embedded credentials to be rejected")
	}
	project, err := repository.SetProjectRepository("prj-demo", api.SetProjectRepositoryRequest{URL: "https://github.com/acme/model.git", DefaultBranch: "develop"}, "user")
	if err != nil {
		t.Fatal(err)
	}
	if project.Repository == nil || project.Repository.Provider != "github" || project.Repository.DefaultBranch != "develop" {
		t.Fatalf("unexpected repository metadata: %#v", project.Repository)
	}
}

func TestProjectRepositoryAddressMustNameARepository(t *testing.T) {
	repository := New()
	for address, provider := range map[string]string{
		"https://github.com/acme/model":                              "github",
		"https://GitHub.com/acme/model.git/":                         "github",
		"git@github.com:acme/model.git":                              "github",
		"https://gitlab.com/group/team/model":                        "gitlab",
		"https://bitbucket.org/acme/model":                           "bitbucket",
		"https://git.example.com:8443/model.git":                     "git",
		"git@git.example.com:/srv/git/model.git":                     "git",
		"https://dev.azure.com/acme/shop/_git/model":                 "git",
		"https://git.example.com/mirrors/github.com/ab":              "git",
		"https://github.com.example.net/acme/model":                  "git",
		"https://github.com./acme/model":                             "github",
		"git@GitHub.com.:acme/model.git":                             "github",
		"git@git.example.com:team/service@v2.git":                    "git",
		"git@build_host:model.git":                                   "git",
		"https://192.0.2.7/acme/model":                               "git",
		"https://[2001:db8::7]:8443/acme/model":                      "git",
		"git@[2001:db8::7]:acme/model.git":                           "git",
		"git@[fe80::1%eth0]:acme/model.git":                          "git",
		"https://my--git.example.com/acme/model":                     "git",
		"https://bücher.example/acme/model":                          "git",
		"https://भारत.example/acme/model":                            "git",
		"https://gİthub.com/acme/model":                              "git",
		"https://ｇithub.com/acme/model":                              "git",
		"git@ｇithub.com:acme/model.git":                              "git",
		"https://bitbuc\u212Aet.org/acme/model":                      "git",
		"https://" + strings.Repeat("a", 63) + ".example/acme/model": "git",
		"git@[2001:DB8::7]:acme/model.git":                           "git",
		"https://github.com//acme/%6Dodel":                           "github",
		"https://github.com:65535/acme/model":                        "github",
		"https://git.example.com:1/model.git":                        "git",
		"git@git.example.com:./model.git":                            "git",
		"git@git.example.com:team/model/.git":                        "git",
		"https://dev.azure.com/acme/My%20Shop/_git/model":            "git",
		// 252 bytes. In small letters it has 352.
		"https://" + strings.Repeat("ȺȺ.", 50) + "aa/acme/model": "git",
	} {
		project, err := repository.SetProjectRepository("prj-demo", api.SetProjectRepositoryRequest{URL: address}, "user")
		if err != nil {
			t.Errorf("%s was refused: %v", address, err)
			continue
		}
		if project.Repository.Provider != provider {
			t.Errorf("%s has provider %q, want %q", address, project.Repository.Provider, provider)
		}
	}
	// As text: a project shares its repository with the store, so a later change
	// in place would show up in a copy of the project too.
	stored := func() string {
		project, err := repository.Project("prj-demo")
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(project)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	before := stored()
	for _, address := range []string{
		"", "acme/model", "github.com/acme/model", "http://github.com/acme/model", "https://",
		"https://github.com", "https://github.com/", "https://github.com/acme", "https://git.example.com",
		"https://github.com/acme/.git", "https://github.com/acme//model", "https://github.com/acme/..",
		"https://github.com/acme/model/tree/main", "https://gitlab.com/acme/model/-/tree/main",
		"https://github.com/acme/model?tab=readme", "https://github.com/acme/model#readme", "https://github.com/acme/my model",
		"https://token@github.com/acme/model", "git@github.com", "git@github.com:", "git@github.com:acme", "git@:acme/model",
		"https://github.com./acme/model/tree/main", "git@github.com.:acme", "https://github.com../acme/model", "https://-/acme/model",
		"git@github.com?x:acme/model.git", "git@github.com#x:acme/model.git", "git@user@github.com:acme/model.git",
		"git@github.com/x:acme/model.git", "git@github.com:acme/model.git?x", "git@github.com:acme/model.git#x", "git@[2001:db8::7:acme/model", "git@[2001:db8::7]:",
		"https://git..example.com/acme/model", "https://.example.com/acme/model", "git@foo.-bar.example:model.git", "git@foo-.example:model.git",
		"git@[fe80::1%eth0?x]:acme/model.git", "git@[fe80::1%eth0#x]:acme/model.git", "git@[fe80::1%a@b]:acme/model.git", "git@[fe80::1%a/b]:acme/model.git",
		"git@[2001:db8::7.]:acme/model.git", "git@[github.com]:acme/model.git", "git@[192.0.2.7]:acme/model.git", "git@[]:acme/model.git",
		"https://[2001:db8::7.]/acme/model", "https://[github.com]/acme/model", "https://[192.0.2.7]/acme/model", "https://2001:db8::7/acme/model",
		"https://github.com:65536/acme/model", "https://github.com:0/acme/model", "https://git.example.com:99999999999999999999/model.git",
		"git@github.com:./acme/model.git", "git@git.example.com:./", "git@git.example.com:.git", "git@git.example.com:.git/model", "https://github.com/acme/model/.git", "git@git.example.com:././model.git", "https://git.example.com/./model.git",
		"git@github.com:org/mo\x00del.git", "git@git.example.com:mo\x1bdel.git", "git@git.example.com:mo\x7fdel.git", "git@git.example.com:my\u00a0model.git",
		"https://github.com/org/mo\x00del", "https://github.com/org/mo%00del", "https://git.example.com/mo%0Adel.git",
		"https://github.com:/org/model", "https://[2001:db8::7]:/org/model",
		"https://" + strings.Repeat("a", 64) + ".example/acme/model", "https://" + strings.Repeat("a.", 126) + "ab/acme/model",
	} {
		if _, err := repository.SetProjectRepository("prj-demo", api.SetProjectRepositoryRequest{URL: address}, "user"); err == nil {
			t.Errorf("%q was accepted", address)
		}
		if address == "" {
			continue // A project can be created without a repository.
		}
		if _, err := repository.CreateProject(api.CreateProjectRequest{Name: "With a repository", Template: "blank", RepositoryURL: address}, "user"); err == nil {
			t.Errorf("a project was created with %q", address)
		}
	}
	for _, branch := range refusedBranches {
		if _, err := repository.SetProjectRepository("prj-demo", api.SetProjectRepositoryRequest{URL: "https://github.com/acme/model", DefaultBranch: branch}, "user"); err == nil {
			t.Errorf("branch %q was accepted", branch)
		}
	}
	for _, branch := range []string{"feature/model.v2", "a@b", "@", "@a", "Head", "HEAD/a", "a.lock.b", "a-", "ünïcode", "user/a{b}"} {
		if !gitBranchName(branch) {
			t.Errorf("branch %q was refused", branch)
		}
	}
	if after := stored(); after != before {
		t.Errorf("a refused address changed the project:\n%s\n%s", before, after)
	}
}

var refusedBranches = []string{
	"ma\x00in", "ma\nin", "ma\tin", "ma\x7fin", "-main", "a..b", "a b", "a~b", "a^b", "a:b", "a?b", "a*b", "a[b", "a\\b",
	"HEAD", "a@{b", "main.", "main.lock", "main.lock/a", "feature//model", "feature/.hidden", ".hidden", "/main", "main/",
}

func TestPipelineDefinitionCreatesRunFromValidatedDAG(t *testing.T) {
	repository := New()
	definition, err := repository.UpsertPipelineDefinition("", api.UpsertPipelineDefinitionRequest{
		ProjectID: "prj-demo", Name: "feature-train", Version: "1", ExecutionMode: "functions",
		Jobs: []api.PipelineJob{
			{Name: "features", Kind: "function", Function: "features-fn", Resources: api.JobResources{Memory: "512Mi"}},
			{Name: "train", Kind: "function", Function: "train-fn", DependsOn: []string{"features"}, Retries: 2},
		},
	}, "engineer")
	if err != nil {
		t.Fatal(err)
	}
	run, err := repository.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: "prj-demo", DefinitionID: definition.ID, Parameters: map[string]any{"date": "2026-07-20"}}, "engineer")
	if err != nil {
		t.Fatal(err)
	}
	if run.ExecutionMode != "functions" || run.Name != "feature-train" || len(run.Steps) != 2 || run.Steps[1].DependsOn[0] != "features" {
		t.Fatalf("unexpected compiled run: %#v", run)
	}
}

func TestPipelineDefinitionRejectsCycles(t *testing.T) {
	repository := New()
	_, err := repository.UpsertPipelineDefinition("", api.UpsertPipelineDefinitionRequest{
		ProjectID: "prj-demo", Name: "cycle", Version: "1", ExecutionMode: "functions",
		Jobs: []api.PipelineJob{
			{Name: "a", Kind: "function", Function: "a", DependsOn: []string{"b"}},
			{Name: "b", Kind: "function", Function: "b", DependsOn: []string{"a"}},
		},
	}, "engineer")
	if err == nil {
		t.Fatal("expected cyclic definition to be rejected")
	}
}

func TestContainerPipelineDefaultsMatchExecutorAndRetriesAreBounded(t *testing.T) {
	normalized, err := ValidatePipelineDefinition(api.UpsertPipelineDefinitionRequest{
		ProjectID: "prj-demo", Name: "container-defaults", Version: "1", ExecutionMode: "prefect",
		Jobs: []api.PipelineJob{{Name: "train", Kind: "container", Image: "trainer:1"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	resources := normalized.Jobs[0].Resources
	if resources.CPU != "500m" || resources.Memory != "1Gi" {
		t.Fatalf("executor defaults were not persisted for admission and UI: %#v", resources)
	}
	normalized.Jobs[0].Retries = 11
	if _, err := ValidatePipelineDefinition(normalized); err == nil {
		t.Fatal("unbounded container retries must be rejected")
	}
	normalized.Jobs[0].Retries = 0
	normalized.Jobs[0].Kind, normalized.Jobs[0].Function = "function", "train-fn"
	if _, err := ValidatePipelineDefinition(normalized); err == nil {
		t.Fatal("prefect definitions must not accept jobs the container executor cannot run")
	}
}

func TestFunctionRequestValidatesRuntimeAndTriggers(t *testing.T) {
	valid := api.DeployFunctionRequest{ProjectID: "prj-demo", Name: "score-events", Image: "registry/score:1", CPU: "500m", Memory: "1Gi", Annotations: map[string]string{"topic": "cron-function", "schedule": "*/5 * * * *", "io.kionga.invocation": "async"}}
	if err := ValidateFunctionRequest(valid); err != nil {
		t.Fatalf("valid function rejected: %v", err)
	}
	invalid := valid
	invalid.Name = "Score Events"
	if err := ValidateFunctionRequest(invalid); err == nil {
		t.Fatal("invalid DNS label should be rejected")
	}
}

func TestAgentRequestValidatesRunnableContract(t *testing.T) {
	request := api.DeployAgentRequest{
		ProjectID: " prj-demo ", Name: " support-agent ", Version: " 1.0.0 ",
		Image: " ghcr.io/acme/support:1.0.0 ", GraphModule: " agents.support.graph:build ",
		LLMBackend: " openai-compatible ", Tools: []string{" search "},
	}
	if err := NormalizeAgentRequest(&request); err != nil {
		t.Fatalf("valid agent contract rejected: %v", err)
	}
	if request.Name != "support-agent" || request.GraphModule != "agents.support.graph:build" || request.Tools[0] != "search" {
		t.Fatalf("agent contract was not normalized: %#v", request)
	}

	invalid := []api.DeployAgentRequest{
		{ProjectID: "prj-demo", Name: "Support Agent", Version: "1", Image: "image:1", GraphModule: "agents.support:build"},
		{ProjectID: "prj-demo", Name: "support", Version: "bad version", Image: "image:1", GraphModule: "agents.support:build"},
		{ProjectID: "prj-demo", Name: "support", Version: "1", Image: "image:latest --privileged", GraphModule: "agents.support:build"},
		{ProjectID: "prj-demo", Name: "support", Version: "1", Image: "image:1", GraphModule: "not-importable"},
		{ProjectID: "prj-demo", Name: "support", Version: "1", Image: "image:1", GraphModule: "agents.support:build", LLMBackend: "unknown"},
		{ProjectID: "prj-demo", Name: "support", Version: "1", Image: "image:1", GraphModule: "agents.support:build", Tools: []string{"search", "search"}},
	}
	for index := range invalid {
		if err := NormalizeAgentRequest(&invalid[index]); err == nil {
			t.Errorf("invalid agent contract %d was accepted", index)
		}
	}
}

func TestAgentLLMBackendsAcceptedAndRejected(t *testing.T) {
	for _, backend := range AgentLLMBackends {
		req := api.DeployAgentRequest{ProjectID: "prj-demo", Name: "support", Version: "1", Image: "image:1", GraphModule: "agents.support:build", LLMBackend: backend}
		if err := NormalizeAgentRequest(&req); err != nil {
			t.Errorf("backend %q from AgentLLMBackends was rejected: %v", backend, err)
		}
	}
	req := api.DeployAgentRequest{ProjectID: "prj-demo", Name: "support", Version: "1", Image: "image:1", GraphModule: "agents.support:build", LLMBackend: "vllm"}
	err := NormalizeAgentRequest(&req)
	if err == nil || err.Error() != "agent llm_backend must be mock, openai, anthropic, openai-compatible, or self-hosted" {
		t.Fatalf("vllm must be rejected with the documented message, got %v", err)
	}
}

// The console deploy form must offer exactly the backends the gateway accepts,
// in the same order. The frontend list is parsed from source so a change on
// either side fails here.
func TestConsoleAgentBackendsMatchGateway(t *testing.T) {
	source, err := os.ReadFile(filepath.Join("..", "..", "..", "frontend", "features", "agents", "agentBackends.ts"))
	if err != nil {
		t.Fatal(err)
	}
	entry := regexp.MustCompile(`\{\s*value:\s*'([^']+)',\s*label:\s*'([^']+)'\s*\}`)
	var values []string
	for _, match := range entry.FindAllStringSubmatch(string(source), -1) {
		if match[1] != match[2] {
			t.Errorf("label %q must equal value %q", match[2], match[1])
		}
		values = append(values, match[1])
	}
	if len(values) == 0 {
		t.Fatal("no backends parsed from agentBackends.ts; the file format changed")
	}
	if !slices.Equal(values, AgentLLMBackends) {
		t.Fatalf("console backends %v differ from gateway backends %v", values, AgentLLMBackends)
	}
	if !strings.Contains(string(source), "DEFAULT_AGENT_LLM_BACKEND: AgentLLMBackend = 'mock'") {
		t.Error("the console default backend must stay mock")
	}
}

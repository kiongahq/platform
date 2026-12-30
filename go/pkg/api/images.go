package api

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Images are container images people build through Kionga, from a Git
// repository or a Dockerfile written in the console, for applications,
// functions, agents and pipeline steps to run. They exist only on Kubernetes:
// the gateway records the image and creates one KiongaImageBuild custom
// resource per build, which the operator runs.

const (
	// MaxInlineDockerfile is the largest Dockerfile an image may carry.
	MaxInlineDockerfile = 64 << 10
	// MaxBuildArgs and MaxBuildArgValue match the KiongaImageBuild schema.
	MaxBuildArgs     = 32
	MaxBuildArgValue = 2048
	// MaxImageBuildHistory is how many builds an image remembers.
	MaxImageBuildHistory = 30
	// ImageBuildCPU and ImageBuildMemory are what one build may use, as the
	// operator limits it.
	ImageBuildCPU    = "2"
	ImageBuildMemory = "4Gi"
)

// Statuses of an image build. The last three are final.
const (
	ImageBuildPending   = "pending"
	ImageBuildRunning   = "running"
	ImageBuildSucceeded = "succeeded"
	ImageBuildFailed    = "failed"
	ImageBuildCancelled = "cancelled"
)

// ImageBuildArg is one Dockerfile ARG value. It is stored and shown in plain
// text: never a place for a secret.
type ImageBuildArg struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// ImageRequest creates or replaces an image. Exactly one of source and
// inline_dockerfile is set.
type ImageRequest struct {
	Name             string             `json:"name"`
	ProjectID        string             `json:"project_id"`
	Description      string             `json:"description,omitempty"`
	Source           *ApplicationSource `json:"source,omitempty"`
	InlineDockerfile string             `json:"inline_dockerfile,omitempty"`
	BuildArgs        []ImageBuildArg    `json:"build_args,omitempty"`
	// GitSecretRef names a Kubernetes Secret with a "token" key that reads a
	// private source.git.
	GitSecretRef string `json:"git_secret_ref,omitempty"`
}

// Image is a recorded image with its builds, newest first.
type Image struct {
	ID               string             `json:"id"`
	Name             string             `json:"name"`
	ProjectID        string             `json:"project_id"`
	Description      string             `json:"description,omitempty"`
	Source           *ApplicationSource `json:"source,omitempty"`
	InlineDockerfile string             `json:"inline_dockerfile,omitempty"`
	BuildArgs        []ImageBuildArg    `json:"build_args,omitempty"`
	GitSecretRef     string             `json:"git_secret_ref,omitempty"`
	// LatestImage is the address, by digest, of the last build that
	// succeeded. It outlives that build's place in the history.
	LatestImage string `json:"latest_image,omitempty"`
	// Repositories are the addresses without digest or tag that builds of
	// this image were pushed to.
	Repositories []string     `json:"repositories,omitempty"`
	BuildCount   int          `json:"build_count"`
	Builds       []ImageBuild `json:"builds,omitempty"`
	// Deleting is set before the builds of an image are stopped to delete it.
	// Such an image takes no new build.
	Deleting  bool      `json:"deleting,omitempty"`
	CreatedBy string    `json:"created_by,omitempty"`
	UpdatedBy string    `json:"updated_by,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ImageBuild is one build in an image's history.
type ImageBuild struct {
	// ID names the KiongaImageBuild.
	ID     string `json:"id"`
	Number int    `json:"number"`
	Status string `json:"status"`
	// Image is the pushed address by digest, set once the build succeeds.
	Image   string `json:"image,omitempty"`
	Message string `json:"message,omitempty"`
	// Source is what a Git build used; empty for a Dockerfile written in Kionga.
	Source          *ApplicationSource `json:"source,omitempty"`
	GitSecretRef    string             `json:"git_secret_ref,omitempty"`
	CancelRequested bool               `json:"cancel_requested,omitempty"`
	StartedBy       string             `json:"started_by,omitempty"`
	// Arrived is set once Kubernetes is known to have had the build. Whoever
	// did not know that when they looked for it cannot give it up as missing.
	Arrived     bool       `json:"arrived,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	StartedAt   *time.Time `json:"started_at,omitempty"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
}

// Finished reports a status that never changes again.
func (b ImageBuild) Finished() bool {
	return b.Status == ImageBuildSucceeded || b.Status == ImageBuildFailed || b.Status == ImageBuildCancelled
}

// ImageBuildLost is the message of a build that ended because it was not in
// Kubernetes.
const ImageBuildLost = "the build is no longer in Kubernetes, so its result is unknown; start a new build"

// Lost reports a build that was given up as missing. Its resource, should it
// appear after all, is to be removed.
func (b ImageBuild) Lost() bool {
	return b.Status == ImageBuildFailed && b.Message == ImageBuildLost
}

// ImageID identifies an image by its project and name: two projects may use
// one name.
func ImageID(projectID, name string) string {
	return digestedDNSName("", projectID+"/"+name, name)
}

var imageRepositoryPart = regexp.MustCompile(`^[a-z0-9]+(-+[a-z0-9]+)*$`)

// ImageRepositoryName is the repository of an image below the install's
// registry prefix: <project>.<name>. Neither part has a dot, so two images
// never share one.
func ImageRepositoryName(projectID, name string) string {
	if len(projectID) <= 64 && imageRepositoryPart.MatchString(projectID) {
		return projectID + "." + name
	}
	return digestedDNSName("p-", projectID, "project") + "." + name
}

// NormalizeImageRequest trims and validates a request and returns every
// issue at once. It is pure: the same request always yields the same result.
func NormalizeImageRequest(req *ImageRequest) error {
	var issues FieldIssues
	add := func(field, message string) { issues = append(issues, FieldIssue{Field: field, Message: message}) }
	req.Name = strings.TrimSpace(req.Name)
	req.ProjectID = strings.TrimSpace(req.ProjectID)
	req.Description = strings.TrimSpace(req.Description)
	req.GitSecretRef = strings.TrimSpace(req.GitSecretRef)
	if !dnsLabel.MatchString(req.Name) {
		add("name", "must be lowercase letters, digits and hyphens, starting with a letter, at most 45 characters")
	}
	if req.ProjectID == "" {
		add("project_id", "is required")
	}
	if utf8.RuneCountInString(req.Description) > 500 {
		add("description", "must be at most 500 characters")
	}
	req.Source = trimSource(req.Source)
	inline := strings.TrimSpace(req.InlineDockerfile) != ""
	switch {
	case inline && req.Source != nil:
		add("source", "set either a Git source or a Dockerfile, not both")
	case !inline && req.Source == nil:
		add("source", "a Git source or a Dockerfile is required")
	case inline:
		req.InlineDockerfile = strings.ReplaceAll(req.InlineDockerfile, "\r\n", "\n")
		if len(req.InlineDockerfile) > MaxInlineDockerfile {
			add("inline_dockerfile", "must be at most 64 KiB")
		}
		if !utf8.ValidString(req.InlineDockerfile) || strings.ContainsRune(req.InlineDockerfile, 0) {
			add("inline_dockerfile", "must be plain text")
		} else if !hasFrom(req.InlineDockerfile) {
			add("inline_dockerfile", "needs a FROM line that names the image to start from")
		}
		if req.GitSecretRef != "" {
			add("git_secret_ref", "is only used with a Git source")
		}
	default:
		req.InlineDockerfile = ""
		checkSource(req.Source, "must be an https:// Git URL without credentials or a query (?); name a Secret to read a private repository", add)
		if req.GitSecretRef != "" && !secretName.MatchString(req.GitSecretRef) {
			add("git_secret_ref", "is not a valid Secret name")
		}
	}
	if len(req.BuildArgs) > MaxBuildArgs {
		add("build_args", fmt.Sprintf("at most %d build arguments", MaxBuildArgs))
	}
	seen := map[string]bool{}
	for i := range req.BuildArgs {
		arg := &req.BuildArgs[i]
		arg.Name = strings.TrimSpace(arg.Name)
		switch {
		case !envName.MatchString(arg.Name):
			add("build_args", fmt.Sprintf("%q is not a valid build argument name", arg.Name))
		case seen[arg.Name]:
			add("build_args", fmt.Sprintf("%q is set twice", arg.Name))
		case strings.ContainsAny(arg.Value, "\r\n"):
			// The console edits one argument per line.
			add("build_args", fmt.Sprintf("the value of %q must be one line", arg.Name))
		case utf8.RuneCountInString(arg.Value) > MaxBuildArgValue || !utf8.ValidString(arg.Value) || strings.ContainsRune(arg.Value, 0):
			add("build_args", fmt.Sprintf("the value of %q must be text of at most %d characters", arg.Name, MaxBuildArgValue))
		}
		seen[arg.Name] = true
	}
	if len(issues) > 0 {
		return issues
	}
	return nil
}

func hasFrom(dockerfile string) bool {
	return slices.ContainsFunc(strings.Split(dockerfile, "\n"), func(line string) bool {
		fields := strings.Fields(line)
		return len(fields) > 1 && strings.EqualFold(fields[0], "FROM")
	})
}

// trimSource trims a Git source and drops one with no field set.
// Applications and images take the same sources.
func trimSource(source *ApplicationSource) *ApplicationSource {
	if source == nil {
		return nil
	}
	source.Git = strings.TrimSpace(source.Git)
	source.Ref = strings.TrimSpace(source.Ref)
	source.ContextDir = strings.Trim(strings.TrimSpace(source.ContextDir), "/")
	source.Dockerfile = strings.TrimSpace(source.Dockerfile)
	if *source == (ApplicationSource{}) {
		return nil
	}
	return source
}

// checkSource validates a trimmed Git source and fills its default
// Dockerfile. gitMessage explains a refused URL.
func checkSource(source *ApplicationSource, gitMessage string, add func(field, message string)) {
	if !validGitURL(source.Git) {
		add("source.git", gitMessage)
	}
	if source.Ref != "" && (!gitRef.MatchString(source.Ref) || strings.Contains(source.Ref, "..")) {
		add("source.ref", "must be a branch, tag or commit")
	}
	if source.ContextDir != "" && (!relativeFilePath.MatchString(source.ContextDir) || strings.Contains(source.ContextDir, "..")) {
		add("source.context_dir", "must be a relative path inside the repository")
	}
	if source.Dockerfile == "" {
		source.Dockerfile = "Dockerfile"
	}
	if !relativeFilePath.MatchString(source.Dockerfile) || strings.Contains(source.Dockerfile, "..") {
		add("source.dockerfile", "must be a relative path inside the context")
	}
}

// UsesImageRepository reports whether an image reference points into a
// repository, by tag, by digest or bare.
func UsesImageRepository(reference, repository string) bool {
	rest, found := strings.CutPrefix(strings.TrimSpace(reference), repository)
	return found && repository != "" && (rest == "" || rest[0] == ':' || rest[0] == '@')
}

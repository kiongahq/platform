package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/redact"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
	kiongav1 "github.com/kiongahq/platform/pkg/kube/v1alpha1"
)

// Images: container images built from a Git repository or a Dockerfile
// written in the console, pushed to the install's registry and run by digest
// in applications, functions, agents and pipeline steps. Each build is one
// KiongaImageBuild the operator runs. Kubernetes only.

const (
	imageLabel      = "kionga.dev/image"
	imageBuildLabel = "kionga.dev/image-build"
	// imageBuildCancelAnnotation asks the operator to stop a build.
	imageBuildCancelAnnotation = "kionga.dev/cancel-requested"
	imageBuildContainer        = "buildkit"
	// imageBuildGrace is how long a recorded build may be without its custom
	// resource: the record is written first.
	imageBuildGrace = 2 * time.Minute
	// imageBuildLost is the message of a build that ended for that reason.
	imageBuildLost = "the build is no longer in Kubernetes, so its result is unknown; start a new build"
	// maxImageRequest leaves room for a 64 KiB Dockerfile with every
	// character escaped in JSON.
	maxImageRequest = 1 << 20
)

var imageBuildsGVR = schema.GroupVersionResource{Group: "kionga.dev", Version: "v1alpha1", Resource: "kiongaimagebuilds"}

func init() {
	registerRoutes(func(s *Server, mux *http.ServeMux) {
		mux.HandleFunc("GET /api/v1/images", s.images)
		mux.HandleFunc("POST /api/v1/images", s.createImage)
		mux.HandleFunc("GET /api/v1/images/{id}", s.image)
		mux.HandleFunc("PUT /api/v1/images/{id}", s.updateImage)
		mux.HandleFunc("DELETE /api/v1/images/{id}", s.deleteImage)
		mux.HandleFunc("GET /api/v1/images/{id}/builds", s.imageBuilds)
		mux.HandleFunc("POST /api/v1/images/{id}/builds", s.startImageBuild)
		mux.HandleFunc("GET /api/v1/images/{id}/builds/{build}", s.imageBuild)
		mux.HandleFunc("POST /api/v1/images/{id}/builds/{build}/cancel", s.cancelImageBuild)
		mux.HandleFunc("GET /api/v1/images/{id}/builds/{build}/logs", s.imageBuildLogs)
	})
	openapiPaths["/api/v1/images"] = map[string]any{
		"get":  map[string]any{"summary": "List images with their last build and latest address by digest (Kubernetes with a build registry only; otherwise 409 not_configured). Dockerfile text is left out"},
		"post": map[string]any{"summary": "Record an image to build from a Git source or an inline_dockerfile (at most 64 KiB). build_args are stored in plain text and are not for secrets. git_secret_ref names a labelled Kubernetes Secret whose token key reads a private source.git. Starts no build"},
	}
	openapiPaths["/api/v1/images/{id}"] = map[string]any{
		"get":    map[string]any{"summary": "Read an image with its build history"},
		"put":    map[string]any{"summary": "Replace what an image builds; a build that is under way is not affected. The name and project cannot change"},
		"delete": map[string]any{"summary": "Delete an image, stop its build and forget its history. 409 image_in_use names what still runs it. Images already pushed stay in the registry"},
	}
	openapiPaths["/api/v1/images/{id}/builds"] = map[string]any{
		"get":  map[string]any{"summary": "List an image's builds, newest first (the last 30)"},
		"post": map[string]any{"summary": "Start a build; 409 build_active while one is unfinished, image_deleting once a delete has begun"},
	}
	openapiPaths["/api/v1/images/{id}/builds/{build}"] = map[string]any{"get": map[string]any{"summary": "Read one build: pending, running, succeeded, failed or cancelled, with the image address by digest once it succeeded"}}
	openapiPaths["/api/v1/images/{id}/builds/{build}/cancel"] = map[string]any{"post": map[string]any{"summary": "Ask for an unfinished build to stop. A build that completes first keeps its image; 409 build_finished once it has a result"}}
	openapiPaths["/api/v1/images/{id}/builds/{build}/logs"] = map[string]any{"get": map[string]any{"summary": "The end of a build's log (tail, at most 2000 lines), with known secrets removed. Kubernetes keeps a finished build's log for a day"}}
}

// imagesEnablementSteps tell an administrator how to turn image builds on.
var imagesEnablementSteps = []string{
	"Install Kionga on Kubernetes with the Helm chart; Compose installs do not build images.",
	"Create a kubernetes.io/dockerconfigjson Secret in the workload namespace with credentials that may push to your container registry.",
	"Set applications.registry.url and applications.registry.pushSecretName in the chart values (KIONGA_BUILD_REGISTRY and KIONGA_BUILD_PUSH_SECRET on the gateway and the operator), then upgrade the release.",
	"Make sure the cluster's nodes can pull from that registry; a private one needs an image pull Secret in the chart values.",
}

func buildRegistry() string {
	return strings.TrimRight(strings.TrimSpace(os.Getenv("KIONGA_BUILD_REGISTRY")), "/")
}

// imagesRuntime returns the Kubernetes clients, or writes 409 not_configured
// or 503 and returns false.
func (s *Server) imagesRuntime(w http.ResponseWriter) (*kubeAccess, bool) {
	if !kubernetesMode() {
		writeNotConfigured(w, "Images are built only on Kubernetes. This install runs on Compose.", imagesEnablementSteps)
		return nil, false
	}
	if buildRegistry() == "" {
		writeNotConfigured(w, "Image builds need a container registry to push to: KIONGA_BUILD_REGISTRY is not set.", imagesEnablementSteps[1:])
		return nil, false
	}
	access, err := s.kube()
	if err != nil {
		log.Printf("images: Kubernetes client unavailable: %v", err)
		writeError(w, http.StatusServiceUnavailable, "kubernetes_unavailable", errKubernetesUnavailable.Error())
		return nil, false
	}
	return access, true
}

// writeImagesUnavailable answers a failed Kubernetes call in words. The error
// itself can name API server addresses, so it goes to the gateway's log only.
func writeImagesUnavailable(w http.ResponseWriter, doing string, err error) {
	log.Printf("images: %s: %q", doing, err.Error())
	writeError(w, http.StatusBadGateway, "kubernetes_unavailable", doing+" failed: Kubernetes did not answer as expected. Try again; if it keeps failing, the gateway's log has the reason.")
}

// writeImageListError answers a failed list of the custom resources. A
// cluster whose chart is older than this gateway has no such resource, or no
// permission to read it: that is a missing setup step, not an outage.
func writeImageListError(w http.ResponseWriter, doing string, err error) {
	if apierrors.IsNotFound(err) || apierrors.IsForbidden(err) {
		log.Printf("images: %s: %q", doing, err.Error())
		writeNotConfigured(w, "Image builds need a newer Kionga Helm chart: this cluster has no KiongaImageBuild resource the gateway may use.", []string{"Upgrade the Kionga Helm release to a chart that includes image builds, then restart the operator."})
		return
	}
	writeImagesUnavailable(w, doing, err)
}

// visibleImage loads an image the caller may see; otherwise it writes 404,
// the same for a hidden and a missing one.
func (s *Server) visibleImage(w http.ResponseWriter, r *http.Request) (api.Image, bool) {
	item, err := store.GetImage(s.store, r.PathValue("id"))
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		log.Printf("images: read record: %v", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "the image could not be read; try again")
		return api.Image{}, false
	}
	if err != nil || !projectAllowed(s.store, principal(r), item.ProjectID) {
		writeError(w, http.StatusNotFound, "not_found", "image not found")
		return api.Image{}, false
	}
	return item, true
}

// imageView is an image as the API answers it.
type imageView struct {
	api.Image
	// Kind is git or dockerfile.
	Kind      string          `json:"kind"`
	LastBuild *api.ImageBuild `json:"last_build,omitempty"`
}

func viewImage(image api.Image) imageView {
	view := imageView{Image: image, Kind: "git"}
	if image.Source == nil {
		view.Kind = "dockerfile"
	}
	if len(image.Builds) > 0 {
		last := image.Builds[0]
		view.LastBuild = &last
	}
	return view
}

func imageBuildObject(image api.Image, build api.ImageBuild, namespace string) *unstructured.Unstructured {
	spec := map[string]any{"repository": api.ImageRepositoryName(image.ProjectID, image.Name)}
	if image.Source != nil {
		source := map[string]any{"git": image.Source.Git, "dockerfile": image.Source.Dockerfile}
		if image.Source.Ref != "" {
			source["ref"] = image.Source.Ref
		}
		if image.Source.ContextDir != "" {
			source["contextDir"] = image.Source.ContextDir
		}
		spec["source"] = source
	} else {
		spec["inlineDockerfile"] = image.InlineDockerfile
	}
	if len(image.BuildArgs) > 0 {
		args := make([]any, 0, len(image.BuildArgs))
		for _, arg := range image.BuildArgs {
			args = append(args, map[string]any{"name": arg.Name, "value": arg.Value})
		}
		spec["buildArgs"] = args
	}
	if image.GitSecretRef != "" {
		spec["gitSecretRef"] = map[string]any{"name": image.GitSecretRef}
	}
	return newWorkloadObject("KiongaImageBuild", build.ID, namespace, map[string]any{"kionga.dev/project": image.ProjectID, imageLabel: image.ID}, spec)
}

// observeBuild merges a custom resource's status into an unfinished build.
// object is nil when the resource does not exist.
func observeBuild(build api.ImageBuild, object *unstructured.Unstructured, now time.Time) api.ImageBuild {
	if build.Finished() {
		return build
	}
	if object == nil {
		if now.Sub(build.CreatedAt) > imageBuildGrace {
			build.Status, build.CompletedAt = api.ImageBuildFailed, &now
			build.Message = imageBuildLost
		}
		return build
	}
	status := readWorkloadStatus(object)
	at := func(field string) *time.Time {
		text, _ := status.Raw[field].(string)
		value, err := time.Parse(time.RFC3339, text)
		if err != nil {
			return nil
		}
		return &value
	}
	build.StartedAt, build.CompletedAt, build.Message = at("startedAt"), at("completedAt"), status.Message
	switch status.Phase {
	case "Running":
		build.Status = api.ImageBuildRunning
	case "Succeeded":
		image, _ := status.Raw["image"].(string)
		if !strings.Contains(image, "@sha256:") {
			// Succeeded without an address by digest is not a success anyone
			// could use; wait for a status that makes sense.
			return build
		}
		build.Status, build.Image = api.ImageBuildSucceeded, image
	case "Failed":
		build.Status = api.ImageBuildFailed
	case "Cancelled":
		build.Status = api.ImageBuildCancelled
	default:
		build.Status = api.ImageBuildPending
		if build.Message == "" {
			build.Message = "waiting for the operator"
		}
	}
	return build
}

// settleImage refreshes an image's unfinished builds from live, the custom
// resources by name, and records what changed.
func (s *Server) settleImage(image api.Image, live map[string]*unstructured.Unstructured) api.Image {
	observed := []api.ImageBuild{}
	now := time.Now().UTC()
	for i, build := range image.Builds {
		if build.Finished() {
			continue
		}
		object := live[build.ID]
		if object != nil && (object.GetLabels()["kionga.dev/project"] != image.ProjectID || object.GetLabels()[imageLabel] != image.ID) {
			object = nil
		}
		image.Builds[i] = observeBuild(build, object, now)
		observed = append(observed, image.Builds[i])
	}
	if len(observed) == 0 {
		return image
	}
	recorded, err := store.RecordImageBuilds(s.store, image.ID, observed)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			log.Printf("record image %q builds: %v", image.ID, err)
		}
		return image
	}
	return recorded
}

// liveImageBuilds reads the custom resources of one image, or of all images
// when id is empty.
func liveImageBuilds(ctx context.Context, access *kubeAccess, id string) (map[string]*unstructured.Unstructured, error) {
	selector := imageLabel
	if id != "" {
		selector += "=" + id
	}
	list, err := access.dynamic.Resource(imageBuildsGVR).Namespace(access.namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil, err
	}
	live := map[string]*unstructured.Unstructured{}
	for i := range list.Items {
		live[list.Items[i].GetName()] = &list.Items[i]
	}
	return live, nil
}

// refreshImage settles one image, calling Kubernetes only when a build is
// unfinished.
func (s *Server) refreshImage(ctx context.Context, access *kubeAccess, image api.Image) (api.Image, error) {
	if !slices.ContainsFunc(image.Builds, func(build api.ImageBuild) bool { return !build.Finished() }) {
		return image, nil
	}
	live, err := liveImageBuilds(ctx, access, image.ID)
	if err != nil {
		return image, err
	}
	return s.settleImage(image, live), nil
}

func (s *Server) images(w http.ResponseWriter, r *http.Request) {
	access, ok := s.imagesRuntime(w)
	if !ok {
		return
	}
	allowed := allowedProjectIDs(s.store, principal(r))
	project := r.URL.Query().Get("project_id")
	all := store.Images(s.store)
	records := slices.DeleteFunc(slices.Clone(all), func(image api.Image) bool {
		return (allowed != nil && !allowed[image.ProjectID]) || (project != "" && image.ProjectID != project)
	})
	live, err := liveImageBuilds(r.Context(), access, "")
	if err != nil {
		writeImageListError(w, "Reading build status", err)
		return
	}
	items := make([]imageView, 0, len(records))
	for _, image := range records {
		view := viewImage(s.settleImage(image, live))
		view.Builds, view.InlineDockerfile = nil, ""
		items = append(items, view)
	}
	s.removeStrayBuilds(r.Context(), access, live, all)
	writeJSON(w, http.StatusOK, map[string]any{"configured": true, "items": items, "total": len(items)})
}

// readImage is the shared start of every read of one image.
func (s *Server) readImage(w http.ResponseWriter, r *http.Request) (*kubeAccess, api.Image, bool) {
	access, ok := s.imagesRuntime(w)
	if !ok {
		return nil, api.Image{}, false
	}
	image, ok := s.visibleImage(w, r)
	if !ok {
		return nil, api.Image{}, false
	}
	image, err := s.refreshImage(r.Context(), access, image)
	if err != nil {
		writeImageListError(w, "Reading build status", err)
		return nil, api.Image{}, false
	}
	return access, image, true
}

// readBuild is readImage for one of its builds.
func (s *Server) readBuild(w http.ResponseWriter, r *http.Request) (*kubeAccess, api.Image, api.ImageBuild, bool) {
	access, image, ok := s.readImage(w, r)
	if !ok {
		return nil, api.Image{}, api.ImageBuild{}, false
	}
	index := slices.IndexFunc(image.Builds, func(build api.ImageBuild) bool { return build.ID == r.PathValue("build") })
	if index < 0 {
		writeError(w, http.StatusNotFound, "not_found", "build not found")
		return nil, api.Image{}, api.ImageBuild{}, false
	}
	return access, image, image.Builds[index], true
}

func (s *Server) image(w http.ResponseWriter, r *http.Request) {
	if _, image, ok := s.readImage(w, r); ok {
		writeJSON(w, http.StatusOK, viewImage(image))
	}
}

func (s *Server) imageBuilds(w http.ResponseWriter, r *http.Request) {
	if _, image, ok := s.readImage(w, r); ok {
		items := append([]api.ImageBuild{}, image.Builds...)
		writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
	}
}

func (s *Server) imageBuild(w http.ResponseWriter, r *http.Request) {
	if _, _, build, ok := s.readBuild(w, r); ok {
		writeJSON(w, http.StatusOK, build)
	}
}

func (s *Server) createImage(w http.ResponseWriter, r *http.Request) {
	access, ok := s.imagesRuntime(w)
	if !ok {
		return
	}
	var req api.ImageRequest
	r.Body = http.MaxBytesReader(w, r.Body, maxImageRequest)
	if err := decode(r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	s.saveImage(w, r, access, req, true)
}

func (s *Server) updateImage(w http.ResponseWriter, r *http.Request) {
	access, ok := s.imagesRuntime(w)
	if !ok {
		return
	}
	existing, ok := s.visibleImage(w, r)
	if !ok {
		return
	}
	var req api.ImageRequest
	r.Body = http.MaxBytesReader(w, r.Body, maxImageRequest)
	if err := decode(r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	if name := strings.TrimSpace(req.Name); name != "" && name != existing.Name {
		writeApplicationIssues(w, api.FieldIssues{{Field: "name", Message: "cannot change; create a new image instead"}})
		return
	}
	if project := strings.TrimSpace(req.ProjectID); project != "" && project != existing.ProjectID {
		writeApplicationIssues(w, api.FieldIssues{{Field: "project_id", Message: "an image cannot move between projects"}})
		return
	}
	req.Name, req.ProjectID = existing.Name, existing.ProjectID
	s.saveImage(w, r, access, req, false)
}

func (s *Server) saveImage(w http.ResponseWriter, r *http.Request, access *kubeAccess, req api.ImageRequest, create bool) {
	value := principal(r)
	if req.ProjectID == "" && privileged(value) {
		req.ProjectID = "prj-demo"
	}
	if err := api.NormalizeImageRequest(&req); err != nil {
		writeApplicationIssues(w, err)
		return
	}
	if !projectAllowed(s.store, value, req.ProjectID) {
		writeError(w, http.StatusForbidden, "access_denied", "project is not assigned to this user")
		return
	}
	if _, err := s.store.Project(req.ProjectID); err != nil {
		writeApplicationIssues(w, api.FieldIssues{{Field: "project_id", Message: "project not found"}})
		return
	}
	if !s.checkImageSecret(w, r, access, req.GitSecretRef) {
		return
	}
	saved, err := store.SaveImage(s.store, req, create, actor(r))
	if errors.Is(err, store.ErrConflict) {
		writeError(w, http.StatusConflict, "conflict", "an image named "+req.Name+" already exists in this project")
		return
	}
	if err != nil {
		writeMutation(w, saved, err, http.StatusOK)
		return
	}
	writeJSON(w, map[bool]int{true: http.StatusCreated, false: http.StatusOK}[create], viewImage(saved))
}

// checkImageSecret answers 422 when the Git credentials Secret cannot be
// used. A Secret that is missing and one not meant for workloads get the same
// answer, so nobody learns the names of the platform's own Secrets.
func (s *Server) checkImageSecret(w http.ResponseWriter, r *http.Request, access *kubeAccess, name string) bool {
	if name == "" {
		return true
	}
	secret, err := access.core.CoreV1().Secrets(access.namespace).Get(r.Context(), name, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		writeImagesUnavailable(w, "Checking the Git credentials Secret", err)
		return false
	}
	message := ""
	switch {
	case err != nil || secret.Labels[workloadSecretLabel] != "true":
		message = fmt.Sprintf("no Secret %q labelled %s=true exists in namespace %s", name, workloadSecretLabel, access.namespace)
	case len(secret.Data["token"]) == 0:
		message = fmt.Sprintf("Secret %q has no value under the key token", name)
	case strings.ContainsAny(string(secret.Data["token"]), " \t\r\n"):
		message = fmt.Sprintf("the token in Secret %q contains a space or a line break; store it without one", name)
	case len(secret.Data["token"]) < kiongav1.MinGitTokenLength:
		message = fmt.Sprintf("the token in Secret %q is shorter than %d characters, so it could not be kept out of build logs", name, kiongav1.MinGitTokenLength)
	default:
		return true
	}
	writeApplicationIssues(w, api.FieldIssues{{Field: "git_secret_ref", Message: message}})
	return false
}

// enforceImageBuildResources keeps a provisioned user's build inside their
// compute grant, as enforceApplicationResources does for an application.
func enforceImageBuildResources(repository store.Repository, value auth.Principal) error {
	if privileged(value) || !slices.Contains(value.Roles, auth.RoleUser) {
		return nil
	}
	access, err := repository.AccessFor(value.Subject)
	if err != nil {
		return errors.New("no compute grant has been provisioned")
	}
	cpu, err := pipelineQuantity(api.ImageBuildCPU, "cpu")
	if err != nil {
		return err
	}
	memory, err := pipelineQuantity(api.ImageBuildMemory, "memory")
	if err != nil {
		return err
	}
	if cpu > int64(access.Compute.VCPUs)*1000 {
		return fmt.Errorf("a build may use %s CPUs but the grant provides %d", api.ImageBuildCPU, access.Compute.VCPUs)
	}
	if memory > int64(access.Compute.MemoryGB)*(1<<30) {
		return fmt.Errorf("a build may use 4 GiB of memory but the grant provides %d GiB", access.Compute.MemoryGB)
	}
	return nil
}

// startImageBuild records the build, then creates its custom resource. The
// record comes first, so a build nobody can see never runs; a record whose
// resource never appeared is settled as failed by the next read.
func (s *Server) startImageBuild(w http.ResponseWriter, r *http.Request) {
	access, image, ok := s.readImage(w, r)
	if !ok {
		return
	}
	if _, err := s.store.Project(image.ProjectID); err != nil {
		writeError(w, http.StatusConflict, "project_missing", "the image's project no longer exists")
		return
	}
	if err := enforceImageBuildResources(s.store, principal(r)); err != nil {
		writeError(w, http.StatusForbidden, "resource_not_provisioned", err.Error())
		return
	}
	if !s.checkImageSecret(w, r, access, image.GitSecretRef) {
		return
	}
	buildID := image.Name + "-" + randomToken()[:10]
	started, err := store.StartImageBuild(s.store, image.ID, buildID, actor(r))
	if errors.Is(err, store.ErrImageDeleting) {
		writeError(w, http.StatusConflict, "image_deleting", err.Error()+"; if that did not finish, delete it again")
		return
	}
	if errors.Is(err, store.ErrImageBuildActive) {
		writeError(w, http.StatusConflict, "build_active", err.Error()+"; wait for it or cancel it")
		return
	}
	if err != nil {
		writeMutation(w, started, err, http.StatusAccepted)
		return
	}
	build := started.Builds[0]
	// From here on the caller going away must not leave half a build.
	ctx := context.WithoutCancel(r.Context())
	if live, err := liveImageBuilds(ctx, access, image.ID); err != nil {
		log.Printf("list old builds of image %q: %v", image.ID, err)
	} else {
		s.removeStrayBuilds(ctx, access, live, nil)
	}
	builds := access.dynamic.Resource(imageBuildsGVR).Namespace(access.namespace)
	_, createErr := builds.Create(ctx, imageBuildObject(started, build, access.namespace), metav1.CreateOptions{})
	if apierrors.IsInvalid(createErr) || apierrors.IsForbidden(createErr) || apierrors.IsNotFound(createErr) || apierrors.IsBadRequest(createErr) {
		// Kubernetes said no, so nothing runs.
		now := time.Now().UTC()
		build.Status, build.CompletedAt, build.Message = api.ImageBuildFailed, &now, "Kubernetes did not accept the build"
		if _, recordErr := store.RecordImageBuilds(s.store, image.ID, []api.ImageBuild{build}); recordErr != nil {
			log.Printf("record refused build %q: %v", build.ID, recordErr)
		}
		writeImagesUnavailable(w, "Starting the build", createErr)
		return
	}
	// A delete marks the image, then lists its builds. When it listed them
	// before this one existed, the mark or the missing record shows here, also
	// when the answer to the creation was lost. An image that was created again
	// under this name has no record of this build. A build that took so long to
	// arrive that a reader gave it up can have a successor already.
	current, err := store.GetImage(s.store, image.ID)
	late := slices.ContainsFunc(current.Builds, func(item api.ImageBuild) bool { return item.ID == build.ID && lostBuild(item) })
	if errors.Is(err, store.ErrNotFound) || err == nil && (current.Deleting || !holdsBuild(current, build.ID)) {
		if cleanupErr := deleteWorkload(ctx, access.dynamic, imageBuildsGVR, access.namespace, build.ID); cleanupErr != nil {
			log.Printf("remove KiongaImageBuild %q, which nobody waits for: %v", build.ID, cleanupErr)
		}
		if late {
			writeImagesUnavailable(w, "Starting the build", errors.New("the build arrived after it was given up"))
			return
		}
		writeError(w, http.StatusNotFound, "not_found", "image not found")
		return
	}
	if createErr != nil {
		writeImagesUnavailable(w, "Starting the build", createErr)
		return
	}
	if err != nil {
		log.Printf("read image %q after its build started: %v", image.ID, err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "the build was sent to Kubernetes, but its record could not be read; look at the image's builds before you start another")
		return
	}
	writeJSON(w, http.StatusAccepted, build)
}

// lostBuild tells whether a build ended because its resource was missing.
func lostBuild(build api.ImageBuild) bool {
	return build.Status == api.ImageBuildFailed && build.Message == imageBuildLost
}

// holdsBuild tells whether the image's record accounts for a resource of that
// name. It does not for a build that was given up.
func holdsBuild(image api.Image, name string) bool {
	return slices.ContainsFunc(image.Builds, func(build api.ImageBuild) bool { return build.ID == name && !lostBuild(build) })
}

// removeStrayBuilds removes the resources in live that no record accounts for:
// the build is older than the history, its image was deleted, or it was given
// up. It also finishes what a start or a delete could not. known saves reads
// and may be older than live. Only a record that was read after live decides,
// because a build is recorded before its resource exists.
func (s *Server) removeStrayBuilds(ctx context.Context, access *kubeAccess, live map[string]*unstructured.Unstructured, known []api.Image) {
	for name, object := range live {
		id := object.GetLabels()[imageLabel]
		if slices.ContainsFunc(known, func(image api.Image) bool { return image.ID == id && holdsBuild(image, name) }) {
			continue
		}
		image, err := store.GetImage(s.store, id)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			log.Printf("read image %q of KiongaImageBuild %q: %v", id, name, err)
			continue
		}
		if err == nil && holdsBuild(image, name) {
			continue
		}
		if err := deleteWorkload(ctx, access.dynamic, imageBuildsGVR, access.namespace, name); err != nil {
			log.Printf("remove KiongaImageBuild %q without a record: %v", name, err)
		}
	}
}

func (s *Server) cancelImageBuild(w http.ResponseWriter, r *http.Request) {
	access, image, build, ok := s.readBuild(w, r)
	if !ok {
		return
	}
	finished := func() {
		writeError(w, http.StatusConflict, "build_finished", store.ErrImageBuildFinished.Error())
	}
	if build.Finished() {
		finished()
		return
	}
	// The request reaches Kubernetes before it is recorded: a record that
	// says a build is stopping must be true.
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]any{imageBuildCancelAnnotation: "true"}}})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "the request could not be prepared")
		return
	}
	_, err = access.dynamic.Resource(imageBuildsGVR).Namespace(access.namespace).Patch(r.Context(), build.ID, types.MergePatchType, patch, metav1.PatchOptions{})
	if apierrors.IsNotFound(err) {
		writeError(w, http.StatusConflict, "build_starting", "the build is not in Kubernetes yet; try again in a moment")
		return
	}
	if err != nil {
		writeImagesUnavailable(w, "Cancelling the build", err)
		return
	}
	image, err = store.RequestImageBuildCancel(s.store, image.ID, build.ID, actor(r))
	if errors.Is(err, store.ErrImageBuildFinished) {
		finished()
		return
	}
	if err != nil {
		writeMutation(w, build, err, http.StatusAccepted)
		return
	}
	index := slices.IndexFunc(image.Builds, func(item api.ImageBuild) bool { return item.ID == build.ID })
	writeJSON(w, http.StatusAccepted, image.Builds[index])
}

// imageUsers lists what runs an image, in words, for the projects the caller
// may see, and counts the rest.
func (s *Server) imageUsers(r *http.Request, image api.Image) (visible []string, hidden int) {
	repositories := append([]string{buildRegistry() + "/" + workloadNamespace() + ".images." + api.ImageRepositoryName(image.ProjectID, image.Name)}, image.Repositories...)
	uses := func(reference string) bool {
		return slices.ContainsFunc(repositories, func(repository string) bool { return api.UsesImageRepository(reference, repository) })
	}
	value := principal(r)
	allowed := allowedProjectIDs(s.store, value)
	found := func(path, project, words string) {
		// A name is told only to somebody who may open that list and project.
		if (allowed != nil && !allowed[project]) || !auth.Allowed(value, http.MethodGet, path) {
			hidden++
			return
		}
		visible = append(visible, words)
	}
	for _, app := range store.Applications(s.store) {
		if uses(app.Image) {
			found("/api/v1/applications", app.ProjectID, "application "+app.Name)
		}
	}
	for _, function := range s.store.Functions() {
		if uses(function.Image) {
			found("/api/v1/functions", function.ProjectID, "function "+function.Name)
		}
	}
	for _, agent := range s.store.Agents() {
		if uses(agent.Image) {
			found("/api/v1/agents", agent.ProjectID, "agent "+agent.Name)
		}
	}
	for _, model := range s.store.Models() {
		if uses(model.ServingImage) {
			found("/api/v1/models", model.ProjectID, "model "+model.Name)
		}
	}
	for _, pipeline := range s.store.PipelineDefinitions() {
		if slices.ContainsFunc(pipeline.Jobs, func(job api.PipelineJob) bool { return uses(job.Image) }) {
			found("/api/v1/pipelines", pipeline.ProjectID, "pipeline "+pipeline.Name)
		}
	}
	slices.Sort(visible)
	return slices.Compact(visible), hidden
}

func (s *Server) deleteImage(w http.ResponseWriter, r *http.Request) {
	access, ok := s.imagesRuntime(w)
	if !ok {
		return
	}
	image, ok := s.visibleImage(w, r)
	if !ok {
		return
	}
	if visible, hidden := s.imageUsers(r, image); len(visible)+hidden > 0 {
		message := "this image is in use"
		if len(visible) > 0 {
			message += " by " + strings.Join(visible, ", ")
			if hidden > 0 {
				message += " and by something you do not have access to"
			}
		} else {
			message += " by something you do not have access to"
		}
		writeJSON(w, http.StatusConflict, map[string]any{"error": "image_in_use", "message": message + ". Change what runs it first.", "used_by": append([]string{}, visible...)})
		return
	}
	// From here on the image takes no new build. When a later step fails, the
	// record stays, and deleting it again goes on.
	image, err := store.BeginImageDelete(s.store, image, actor(r))
	if errors.Is(err, store.ErrNotFound) {
		w.WriteHeader(http.StatusNoContent) // somebody else just deleted it
		return
	}
	if err != nil {
		writeMutation(w, struct{}{}, err, http.StatusNoContent)
		return
	}
	live, err := liveImageBuilds(r.Context(), access, image.ID)
	if err != nil {
		writeImagesUnavailable(w, "Deleting the image", err)
		return
	}
	// Somebody else can have finished this delete before the list was read. The
	// builds on it can then belong to a new image of the same name.
	current, err := store.GetImage(s.store, image.ID)
	if errors.Is(err, store.ErrNotFound) || err == nil && !store.SameImage(current, image) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err != nil {
		writeMutation(w, struct{}{}, err, http.StatusNoContent)
		return
	}
	for name := range live {
		// The operator's Job and ConfigMap belong to the build and go with it.
		if err := deleteWorkload(r.Context(), access.dynamic, imageBuildsGVR, access.namespace, name); err != nil {
			writeImagesUnavailable(w, "Deleting the image", err)
			return
		}
	}
	if err := store.DeleteImage(s.store, image, actor(r)); err != nil && !errors.Is(err, store.ErrNotFound) {
		writeMutation(w, struct{}{}, err, http.StatusNoContent)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) imageBuildLogs(w http.ResponseWriter, r *http.Request) {
	access, _, build, ok := s.readBuild(w, r)
	if !ok {
		return
	}
	tail := int64(defaultLogTail)
	if raw := r.URL.Query().Get("tail"); raw != "" {
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || value < 1 || value > maxLogTail {
			writeError(w, http.StatusBadRequest, "invalid_request", fmt.Sprintf("tail must be between 1 and %d", maxLogTail))
			return
		}
		tail = value
	}
	pods, err := access.core.CoreV1().Pods(access.namespace).List(r.Context(), metav1.ListOptions{LabelSelector: imageBuildLabel + "=" + build.ID})
	if err != nil {
		writeImagesUnavailable(w, "Reading the log", err)
		return
	}
	answer := map[string]any{"build": build.ID, "status": build.Status, "lines": "", "tail": tail}
	index := slices.IndexFunc(pods.Items, func(pod corev1.Pod) bool { return pod.Labels[imageBuildLabel] == build.ID })
	if index < 0 {
		answer["message"] = "The build has not written a log yet."
		if build.Finished() {
			answer["message"] = "This build's log is gone: Kubernetes keeps it for a day after the build ends, and a cancelled build's log is removed at once."
		}
		writeJSON(w, http.StatusOK, answer)
		return
	}
	secrets, known, err := imageBuildSecrets(r.Context(), access, build, &pods.Items[index])
	if err != nil {
		writeImagesUnavailable(w, "Reading the log", err)
		return
	}
	if !known {
		answer["message"] = "This log is withheld. The Secret with the Git credentials has changed or is gone since the build started, so its token cannot be found in the log and removed. Start a new build to see a log."
		writeJSON(w, http.StatusOK, answer)
		return
	}
	stream, err := openPodLog(r.Context(), access, pods.Items[index].Name, &corev1.PodLogOptions{Container: imageBuildContainer, TailLines: &tail})
	if err != nil {
		// Kubernetes answers 400 while the container has not started.
		if !apierrors.IsBadRequest(err) && !apierrors.IsNotFound(err) {
			writeImagesUnavailable(w, "Reading the log", err)
			return
		}
		answer["message"] = "The build has not written a log yet."
		writeJSON(w, http.StatusOK, answer)
		return
	}
	defer func() { _ = stream.Close() }()
	lines, problem := readLimited(stream, maxLogBytes)
	if problem != "" {
		// The last line may end inside a token, which would not be found.
		lines = lines[:strings.LastIndexByte(strings.TrimSuffix(lines, "\n"), '\n')+1]
	}
	answer["lines"] = redact.With(redact.String(lines), secrets)
	if problem != "" {
		log.Printf("read log of build %q: %q", build.ID, problem)
		answer["message"] = "The log is not complete: it is too long, or reading it stopped early."
	}
	writeJSON(w, http.StatusOK, answer)
}

// imageBuildSecrets are the exact values to remove from a build's log. A
// Dockerfile can print the token it was given, so a token that cannot be read
// is an error, not an unredacted log. The answer is false when the Secret is
// not the one that the operator checked for this pod: nobody knows the token
// that the build had then.
func imageBuildSecrets(ctx context.Context, access *kubeAccess, build api.ImageBuild, pod *corev1.Pod) ([]string, bool, error) {
	if build.GitSecretRef == "" {
		return nil, true, nil
	}
	secret, err := access.core.CoreV1().Secrets(access.namespace).Get(ctx, build.GitSecretRef, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	token := string(secret.Data["token"])
	if len(token) < kiongav1.MinGitTokenLength || pod.Annotations[kiongav1.GitSecretVersionAnnotation] != kiongav1.GitSecretVersion(secret) {
		return nil, false, nil
	}
	return []string{token, base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token)), base64.StdEncoding.EncodeToString([]byte(token))}, true, nil
}

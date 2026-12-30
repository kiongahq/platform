package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	// ImageBuildPending waits for a free build slot, or was just accepted.
	ImageBuildPending = "Pending"
	// ImageBuildRunning has a build Job.
	ImageBuildRunning = "Running"
	// ImageBuildSucceeded pushed an image; status.image has its digest.
	ImageBuildSucceeded = "Succeeded"
	// ImageBuildFailed is final; status.message says why.
	ImageBuildFailed = "Failed"
	// ImageBuildCancelled was stopped on request before it finished.
	ImageBuildCancelled = "Cancelled"

	// ImageBuildCancelAnnotation set to "true" on a KiongaImageBuild asks the
	// operator to stop it. The spec never changes, so the request is not part
	// of it. A build that finished before the operator saw the request keeps
	// its result.
	ImageBuildCancelAnnotation = "kionga.dev/cancel-requested"

	// GitTokenKey is the key of a Git credentials Secret.
	GitTokenKey = "token"
	// MinGitTokenLength is the shortest token that is accepted: build logs
	// cannot be cleared of a shorter one.
	MinGitTokenLength = 8

	// GitTokenCopyAnnotation on the pod of a build names the copy of the Git
	// credentials that the operator made for it (GitTokenCopy).
	GitTokenCopyAnnotation = "kionga.dev/git-token-copy"
)

// GitTokenCopy names the immutable Secret with the token of one build. With the
// UID it can only be this one, whose token never was another. It says nothing
// about the token.
func GitTokenCopy(secret *corev1.Secret) string {
	return secret.Name + "/" + string(secret.UID)
}

// BuildArg is one ARG value of a Dockerfile. Build arguments are stored in
// plain text here and in the image history; they are not for secrets.
type BuildArg struct {
	// +kubebuilder:validation:Pattern=`^[A-Za-z_][A-Za-z0-9_]*$`
	// +kubebuilder:validation:MaxLength=128
	Name string `json:"name"`
	// +kubebuilder:validation:MaxLength=2048
	// +optional
	Value string `json:"value,omitempty"`
}

// ImageBuildSpec describes one build of one image. It never changes: a new
// build is a new object.
//
// +kubebuilder:validation:XValidation:rule="has(self.source) != has(self.inlineDockerfile)",message="set exactly one of source or inlineDockerfile"
// +kubebuilder:validation:XValidation:rule="!has(self.gitSecretRef) || has(self.source)",message="gitSecretRef needs source"
// +kubebuilder:validation:XValidation:rule="!has(self.source) || !self.source.git.contains('?')",message="source.git must not have a query (?), which can hold a credential; name a Secret in gitSecretRef"
type ImageBuildSpec struct {
	// Repository is the image repository below the operator's registry prefix.
	// The operator pushes to <registry>/<namespace>.images.<repository>, which
	// no application or function build can use.
	// +kubebuilder:validation:Pattern=`^[a-z0-9]+((\.|-+)[a-z0-9]+)*$`
	// +kubebuilder:validation:MaxLength=128
	Repository string `json:"repository"`
	// Source builds a Dockerfile from a Git repository.
	// +optional
	Source *SourceSpec `json:"source,omitempty"`
	// InlineDockerfile is the text of a Dockerfile to build with an empty
	// context: it can FROM, RUN and ADD URLs, but has no files to COPY.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=65536
	// +optional
	InlineDockerfile string `json:"inlineDockerfile,omitempty"`
	// BuildArgs are ARG values for the Dockerfile. They are not secret.
	// +kubebuilder:validation:MaxItems=32
	// +listType=map
	// +listMapKey=name
	// +optional
	BuildArgs []BuildArg `json:"buildArgs,omitempty"`
	// GitSecretRef names a Secret in the same namespace whose key "token"
	// reads source.git. The Secret must carry the label
	// kionga.dev/workload-secret=true. The token is offered to the host of
	// source.git only.
	// +optional
	GitSecretRef *SecretReference `json:"gitSecretRef,omitempty"`
}

// ImageBuildStatus is the observed state of a KiongaImageBuild.
type ImageBuildStatus struct {
	// Phase is Pending, Running, Succeeded, Failed or Cancelled. The last
	// three are final.
	Phase string `json:"phase,omitempty"`
	// Image is the pushed image by digest, set once the build succeeds.
	Image string `json:"image,omitempty"`
	// JobName is the build Job. It is recorded before the Job is created, so
	// a build whose Job later disappears is never started a second time.
	JobName            string             `json:"jobName,omitempty"`
	StartedAt          *metav1.Time       `json:"startedAt,omitempty"`
	CompletedAt        *metav1.Time       `json:"completedAt,omitempty"`
	Message            string             `json:"message,omitempty"`
	ObservedGeneration int64              `json:"observedGeneration,omitempty"`
	Conditions         []metav1.Condition `json:"conditions,omitempty"`
}

// KiongaImageBuild builds one container image and pushes it to the install's
// registry. Applications, functions, agents and pipeline steps can then run
// it by digest.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Status",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Image",type=string,JSONPath=`.status.image`,priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:validation:XValidation:rule="size(self.metadata.name) <= 57",message="name must be at most 57 characters"
type KiongaImageBuild struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="a build never changes; create a new KiongaImageBuild"
	Spec   ImageBuildSpec   `json:"spec"`
	Status ImageBuildStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type KiongaImageBuildList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []KiongaImageBuild `json:"items"`
}

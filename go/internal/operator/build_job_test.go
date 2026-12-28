package operator

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kiongav1 "github.com/kiongahq/platform/pkg/kube/v1alpha1"
)

// The build Jobs of applications and functions are recorded in testdata.
// Applications, functions and image builds share one implementation, so this
// holds what a source workload gets while image builds change around it.
// KIONGA_UPDATE_GOLDEN=1 rewrites the files after an intended change.
func TestWorkloadBuildJobsAreUnchanged(t *testing.T) {
	source := &kiongav1.SourceSpec{Git: "https://github.com/acme/billing.git", Ref: "v1.4", ContextDir: "services/api", Dockerfile: "Dockerfile.prod"}
	app := &kiongav1.KiongaApplication{ObjectMeta: metav1.ObjectMeta{Name: "billing", Namespace: testNamespace}}
	for name, config := range map[string]WorkloadConfig{
		"private-registry": {ImagePullSecrets: []corev1.LocalObjectReference{{Name: "pull"}}, Build: BuildConfig{Registry: "registry.example.net/kionga", PushSecret: "registry-push", Image: "buildkit@sha256:1"}},
		"open-registry":    {Build: BuildConfig{Registry: "registry.internal:5000", Image: "buildkit@sha256:1", Insecure: true}},
	} {
		t.Run(name, func(t *testing.T) {
			reconciler := &WorkloadReconciler{Kind: ApplicationKind, Config: config}
			got, err := json.MarshalIndent(reconciler.buildJob(app, source, "billing-build-abc", "abc"), "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join("testdata", "workload-build-job-"+name+".json")
			if os.Getenv("KIONGA_UPDATE_GOLDEN") == "1" {
				if err := os.WriteFile(path, append(got, '\n'), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(want) != string(got)+"\n" {
				t.Fatalf("the build Job of a source workload changed:\n%s", got)
			}
		})
	}
}

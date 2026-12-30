package httpapi

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/kiongahq/platform/internal/auth"
	platformapi "github.com/kiongahq/platform/pkg/api"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

var workspaceResource = schema.GroupVersionResource{Group: "kionga.dev", Version: "v1alpha1", Resource: "kiongaworkspaces"}
var agentIdentityResource = schema.GroupVersionResource{Group: "kionga.dev", Version: "v1alpha1", Resource: "kiongaagents"}
var secretResource = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}

// WorkspaceIdentity authenticates only requests arriving on the internal-only
// workspace API listener. It never trusts a caller-supplied subject or role.
// The ordinary RBAC resolver still checks current grants on every request.
func WorkspaceIdentity(next http.Handler, client dynamic.Interface, namespace, localToken, localSubject string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/v1/") || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
			http.Error(w, "workspace API request rejected", http.StatusForbidden)
			return
		}
		name := r.Header.Get("X-Kionga-Workspace-Name")
		token := r.Header.Get("X-Kionga-Workspace-Token")
		if token == "" || len(token) > 256 || len(name) > 253 {
			http.Error(w, "workspace credential required", http.StatusUnauthorized)
			return
		}
		identify := func(ctx context.Context) (string, string, int, string) {
			return identifyWorkspace(ctx, client, namespace, localToken, localSubject, name, token)
		}
		subject, projectID, status, message := identify(r.Context())
		if status != 0 {
			http.Error(w, message, status)
			return
		}
		r.Header.Del("X-Kionga-Workspace-Name")
		r.Header.Del("X-Kionga-Workspace-Token")
		roles := []string{auth.RoleUser}
		if namespace == "" {
			roles = []string{auth.RoleAdmin}
		}
		principal := auth.Principal{Subject: subject, Roles: roles, Credential: "workspace", WorkspaceProjectID: projectID}
		ctx := withCredentialCheck(auth.WithPrincipal(r.Context(), principal), func() bool {
			nowSubject, nowProject, status, _ := identify(r.Context())
			return status == 0 && nowSubject == subject && nowProject == projectID
		})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// identifyWorkspace checks a workspace or hosted agent credential against the
// cluster. A non-zero status refuses it. Open streams call it again.
func identifyWorkspace(ctx context.Context, client dynamic.Interface, namespace, localToken, localSubject, name, token string) (subject, projectID string, status int, message string) {
	if namespace != "" {
		if client == nil || name == "" {
			return "", "", http.StatusUnauthorized, "workspace credential rejected"
		}
		workspace, err := client.Resource(workspaceResource).Namespace(namespace).Get(ctx, name, metav1.GetOptions{})
		secretName := name + "-auth"
		if apierrors.IsNotFound(err) {
			agent, agentErr := client.Resource(agentIdentityResource).Namespace(namespace).Get(ctx, name, metav1.GetOptions{})
			if agentErr != nil {
				return "", "", http.StatusUnauthorized, "workspace credential rejected"
			}
			flow, _, _ := unstructured.NestedString(agent.Object, "spec", "flowJSON")
			subject, _, _ = unstructured.NestedString(agent.Object, "spec", "ownerSubject")
			projectID, _, _ = unstructured.NestedString(agent.Object, "spec", "projectID")
			if flow == "" || subject == "" || projectID == "" {
				return "", "", http.StatusForbidden, "agent access revoked"
			}
			secretName = platformapi.AgentAPISecretName(name)
		} else if err != nil {
			return "", "", http.StatusUnauthorized, "workspace credential rejected"
		} else {
			disabled, _, _ := unstructured.NestedBool(workspace.Object, "spec", "disabled")
			services, _, _ := unstructured.NestedStringSlice(workspace.Object, "spec", "services")
			subject, _, _ = unstructured.NestedString(workspace.Object, "spec", "subject")
			projectID, _, _ = unstructured.NestedString(workspace.Object, "spec", "projectID")
			if disabled || subject == "" || (!slices.Contains(services, "workbench") && !slices.Contains(services, "ide") && !slices.Contains(services, "langflow")) {
				return "", "", http.StatusForbidden, "workspace access revoked"
			}
		}
		secret, err := client.Resource(secretResource).Namespace(namespace).Get(ctx, secretName, metav1.GetOptions{})
		if err != nil {
			return "", "", http.StatusUnauthorized, "workspace credential rejected"
		}
		if secret.GetAnnotations()["kionga.dev/subject"] != subject {
			return "", "", http.StatusForbidden, "workspace identity is being updated"
		}
		encoded, _, _ := unstructured.NestedString(secret.Object, "data", "api-token")
		expected, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil || len(expected) < 32 || subtle.ConstantTimeCompare([]byte(token), expected) != 1 {
			return "", "", http.StatusUnauthorized, "workspace credential rejected"
		}
	} else {
		// Shared Compose workspaces exist only in the single-user local profile.
		if !localAccountsEnabled() || os.Getenv("KIONGA_ENVIRONMENT") == "production" || localToken == "" || name != "local" || subtle.ConstantTimeCompare([]byte(token), []byte(localToken)) != 1 {
			return "", "", http.StatusUnauthorized, "workspace credential rejected"
		}
		subject = localSubject
	}
	return subject, projectID, 0, ""
}

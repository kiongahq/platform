package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/policy"
	"github.com/kiongahq/platform/internal/storage"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/internal/tabular"
	"github.com/kiongahq/platform/pkg/api"
)

// A dataset is a project-scoped reference to a prefix in an already governed
// storage bucket. Object credentials and bytes remain with the storage proxy.
const datasetKind = "project_dataset"

var datasetBucketName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)

type projectDataset struct {
	ID          string    `json:"id"`
	ProjectID   string    `json:"project_id"`
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	Bucket      string    `json:"bucket"`
	Prefix      string    `json:"prefix"`
	CreatedAt   time.Time `json:"created_at"`
}

func init() {
	registerRoutes(func(s *Server, mux *http.ServeMux) {
		mux.HandleFunc("POST /api/v1/admin/datasets", s.createProjectDataset)
		mux.HandleFunc("GET /api/v1/datasets", s.projectDatasets)
		mux.HandleFunc("POST /api/v1/datasets/{id}/files", s.importDatasetFile)
		mux.HandleFunc("GET /api/v1/datasets/{id}/objects", s.datasetObjects)
		mux.HandleFunc("GET /api/v1/datasets/{id}/object", s.datasetObject)
		mux.HandleFunc("GET /api/v1/datasets/{id}/location", s.datasetLocation)
		mux.HandleFunc("GET /api/v1/datasets/{id}/preview", s.datasetPreview)
	})
}

// problems says what is wrong with each field, by its name in the request, and
// all of it in one message.
func (d projectDataset) problems() (string, map[string]string) {
	fields := map[string]string{}
	var all []string
	wrong := func(field, message string) {
		fields[field] = message
		all = append(all, message)
	}
	if !connectionName.MatchString(d.Name) {
		wrong("name", "Name: use 2 to 63 lowercase letters, numbers and hyphens, and start with a letter or number.")
	}
	if !datasetBucketName.MatchString(d.Bucket) || strings.Contains(d.Bucket, "..") {
		wrong("bucket", "Bucket: use 3 to 63 lowercase letters, numbers, hyphens and single dots, and start and end with a letter or number.")
	}
	// Object stores limit a key in bytes, not in characters.
	if len(d.Prefix) > 512 || strings.HasPrefix(d.Prefix, "/") || strings.Contains(d.Prefix, "..") {
		wrong("prefix", "Object prefix: use at most 512 bytes (a letter such as é counts as two), no slash at the start and no two dots in a row.")
	}
	if utf8.RuneCountInString(d.Description) > 500 {
		wrong("description", "Description: use at most 500 characters.")
	}
	return strings.Join(all, " "), fields
}

func (s *Server) createProjectDataset(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	var dataset projectDataset
	if err := decode(r, &dataset); err != nil {
		writeDecodeError(w, err)
		return
	}
	if dataset.ProjectID == "" || !projectAllowed(s.store, principal(r), dataset.ProjectID) {
		writeError(w, 403, "forbidden", "Project is not assigned")
		return
	}
	if _, err := s.store.Project(dataset.ProjectID); err != nil {
		writeError(w, 404, "not_found", "Project not found")
		return
	}
	if message, fields := dataset.problems(); message != "" {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "invalid_request", "message": message, "fields": fields})
		return
	}
	// A dataset names a directory-like prefix. Without a trailing slash, a
	// grant for "training/churn" would also include "training/churn-private".
	if dataset.Prefix != "" && !strings.HasSuffix(dataset.Prefix, "/") {
		dataset.Prefix += "/"
	}
	for _, existing := range store.ListDocs[projectDataset](s.store, datasetKind) {
		if existing.ProjectID == dataset.ProjectID && existing.Name == dataset.Name {
			writeError(w, 409, "already_exists", "Dataset name already exists in this project")
			return
		}
	}
	// Refuse only a location the store says is wrong. When the store cannot be
	// asked, the dataset is saved and the response says it was not checked.
	// A person whose policy denies listing the bucket learns nothing about it.
	location := datasetLocation{State: "unverified"}
	if s.authorizerFor(r).allowed(policy.StorageList, policy.BucketResource(dataset.Bucket)) {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		location, _ = findDataset(ctx, dataset)
	}
	if location.State == "missing_bucket" {
		writeError(w, 422, "bucket_not_found", "The object store has no bucket named "+dataset.Bucket+". Create it first, or check the name.")
		return
	}
	// The ID comes from the project and name, so two requests at the same moment
	// cannot both save the name. Older datasets have random IDs; the loop above
	// covers those.
	sum := sha256.Sum256([]byte(dataset.ProjectID + "\x00" + dataset.Name))
	dataset.ID = "ds-" + hex.EncodeToString(sum[:16])
	dataset.CreatedAt = time.Now().UTC()
	saved, err := store.UpdateDoc(s.store, datasetKind, dataset.ID, func(_ projectDataset, exists bool) (projectDataset, error) {
		if exists {
			return projectDataset{}, store.ErrConflict
		}
		return dataset, nil
	}, "dataset.created", actor(r))
	writeMutation(w, struct {
		projectDataset
		Location datasetLocation `json:"location"`
	}{saved, location}, err, http.StatusCreated)
}

func (s *Server) projectDatasets(w http.ResponseWriter, r *http.Request) {
	a := s.authorizerFor(r)
	datasets, withheld := s.visibleDatasets(a)
	type listed struct {
		projectDataset
		CanImport bool `json:"can_import"`
	}
	items := make([]listed, 0, len(datasets))
	for _, dataset := range datasets {
		items = append(items, listed{dataset, canImport(a, dataset)})
	}
	response := map[string]any{"items": items, "total": len(items)}
	if len(withheld) > 0 {
		// Counts only. The names and buckets stay hidden until access is given.
		response["withheld"] = withheld
	}
	writeJSON(w, 200, response)
}

// Why a person who has the project still cannot see one of its datasets.
const (
	datasetNoStorage  = "no_storage_allocation"
	datasetNoBucket   = "bucket_not_assigned"
	datasetListDenied = "denied_by_policy"
)

// datasetAccess is the one rule for who can see that a dataset exists. visible
// is true when the caller can. reason is set when they have the project and
// something else is missing. Callers outside the dataset API rely on it too, so
// it includes the role and service that open that API.
func (s *Server) datasetAccess(a *authorizer, dataset projectDataset) (visible bool, reason string) {
	switch {
	case !auth.Allowed(a.principal, http.MethodGet, "/api/v1/datasets"):
		return false, ""
	case !projectAllowed(s.store, a.principal, dataset.ProjectID):
		return false, ""
	case !storageAllowed(s.store, a.principal, ""):
		return false, datasetNoStorage
	case !storageAllowed(s.store, a.principal, dataset.Bucket):
		return false, datasetNoBucket
	case !a.allowed(policy.StorageList, policy.BucketResource(dataset.Bucket)):
		return false, datasetListDenied
	}
	return true, ""
}

// visibleDatasets returns the datasets the caller can see, and how many more
// each of their projects has for each reason.
func (s *Server) visibleDatasets(a *authorizer) (items []projectDataset, withheld map[string]map[string]int) {
	items, withheld = []projectDataset{}, map[string]map[string]int{}
	for _, dataset := range store.ListDocs[projectDataset](s.store, datasetKind) {
		visible, reason := s.datasetAccess(a, dataset)
		if visible {
			items = append(items, dataset)
		}
		if reason != "" {
			if withheld[dataset.ProjectID] == nil {
				withheld[dataset.ProjectID] = map[string]int{}
			}
			withheld[dataset.ProjectID][reason]++
		}
	}
	return items, withheld
}

// datasetCatalog lists the same datasets in the Catalog, for people who can
// open the dataset API.
func (s *Server) datasetCatalog(a *authorizer) []api.CatalogItem {
	datasets, _ := s.visibleDatasets(a)
	items := make([]api.CatalogItem, 0, len(datasets))
	for _, dataset := range datasets {
		metadata := []string{"project " + dataset.ProjectID}
		if dataset.Description != "" {
			metadata = append(metadata, dataset.Description)
		}
		items = append(items, api.CatalogItem{Name: dataset.Name, Status: "registered", Kind: "dataset", Metadata: metadata})
	}
	return items
}

// authorizedDataset answers the same 404 for a dataset that does not exist and
// for one the caller may not see, so an old ID reveals nothing.
func (s *Server) authorizedDataset(w http.ResponseWriter, r *http.Request) (projectDataset, bool) {
	dataset, err := store.GetDoc[projectDataset](s.store, datasetKind, r.PathValue("id"))
	visible := false
	if err == nil {
		visible, _ = s.datasetAccess(s.authorizerFor(r), dataset)
	}
	if !visible {
		writeError(w, 404, "not_found", "Dataset not found")
		return projectDataset{}, false
	}
	return dataset, true
}

func (s *Server) datasetObjects(w http.ResponseWriter, r *http.Request) {
	dataset, ok := s.authorizedDataset(w, r)
	if !ok {
		return
	}
	suffix := r.URL.Query().Get("prefix")
	if len(suffix) > datasetFolderLimit || strings.Contains(suffix, "..") || strings.HasPrefix(suffix, "/") {
		writeError(w, 422, "invalid_request", "Use a relative object prefix")
		return
	}
	if decision := s.authorizerFor(r).gate(r, policy.StorageList, policy.BucketResource(dataset.Bucket)); !decision.Allowed {
		writeDenied(w, decision)
		return
	}
	var listing storage.Listing
	if storageJSON(r.Context(), "/objects", url.Values{"bucket": {dataset.Bucket}, "prefix": {dataset.Prefix + suffix}}, &listing) != "" {
		writeError(w, http.StatusBadGateway, "storage_unreachable", "The dataset's files could not be listed. Check storage setup and bucket access.")
		return
	}
	writeJSON(w, http.StatusOK, dataset.only(listing, suffix))
}

func (s *Server) datasetObject(w http.ResponseWriter, r *http.Request) {
	dataset, ok := s.authorizedDataset(w, r)
	if !ok {
		return
	}
	key := r.URL.Query().Get("key")
	if !dataset.holds(key) {
		writeError(w, 422, "invalid_request", "Object key is outside this dataset")
		return
	}
	query := url.Values{"bucket": {dataset.Bucket}, "key": {key}}
	r.URL.RawQuery = query.Encode()
	s.storageProxy("/object")(w, r)
}

// datasetLocation is what the object store says about a dataset's prefix.
// State is one of:
//   - readable: a file was opened
//   - listed: something is there, but no file was opened
//   - empty: the bucket exists and nothing is under the prefix
//   - missing_bucket, access_denied: the store refused
//   - unverified: the store could not be asked
type datasetLocation struct {
	State   string `json:"state"`
	Objects int    `json:"objects"`
	Folders int    `json:"folders"`
}

// findDataset lists the dataset's prefix. It also returns the first file with
// content, which the caller may open to prove that reading works.
func findDataset(ctx context.Context, dataset projectDataset) (datasetLocation, string) {
	var listing storage.Listing
	switch problem := storageJSON(ctx, "/objects", url.Values{"bucket": {dataset.Bucket}, "prefix": {dataset.Prefix}}, &listing); problem {
	case "":
	case "missing_bucket", "access_denied":
		return datasetLocation{State: problem}, ""
	default:
		return datasetLocation{State: "unverified"}, ""
	}
	location, first := datasetLocation{State: "empty"}, ""
	listing = dataset.only(listing, "")
	location.Folders = len(listing.Prefixes)
	for _, object := range listing.Objects {
		if strings.HasSuffix(object.Key, "/") {
			continue // A folder marker, not a file.
		}
		location.Objects++
		if first == "" && object.Size > 0 {
			first = object.Key
		}
	}
	if location.Objects+location.Folders > 0 {
		location.State = "listed"
	}
	return location, first
}

// storageJSON reads one storage proxy answer. A non-empty result names the
// problem; "unreachable" covers everything the proxy did not explain.
func storageJSON(ctx context.Context, path string, query url.Values, out any) string {
	response, err := storageGet(ctx, path, query.Encode())
	if err != nil {
		return "unreachable"
	}
	defer func() { _ = response.Body.Close() }()
	decoder := json.NewDecoder(io.LimitReader(response.Body, 4<<20))
	if response.StatusCode != http.StatusOK {
		var refused struct {
			Code string `json:"code"`
		}
		if decoder.Decode(&refused) != nil || refused.Code == "" {
			return "unreachable"
		}
		return refused.Code
	}
	// The proxy repeats what it was asked for. Anything else, such as {} from
	// another service at that address, does not say what the store holds.
	var raw json.RawMessage
	var echo map[string]any
	if decoder.Decode(&raw) != nil || json.Unmarshal(raw, &echo) != nil || json.Unmarshal(raw, out) != nil {
		return "unreachable"
	}
	for name := range query {
		if echo[name] != query.Get(name) {
			return "unreachable"
		}
	}
	return ""
}

func (s *Server) datasetLocation(w http.ResponseWriter, r *http.Request) {
	dataset, ok := s.authorizedDataset(w, r)
	if !ok {
		return
	}
	a := s.authorizerFor(r)
	if decision := a.gate(r, policy.StorageList, policy.BucketResource(dataset.Bucket)); !decision.Allowed {
		writeDenied(w, decision)
		return
	}
	location, first := findDataset(r.Context(), dataset)
	if first != "" && a.allowed(policy.StorageRead, policy.BucketResource(dataset.Bucket)) {
		var preview storage.Preview
		if storageJSON(r.Context(), "/object", url.Values{"bucket": {dataset.Bucket}, "key": {first}}, &preview) == "" {
			location.State = "readable"
		}
	}
	writeJSON(w, http.StatusOK, location)
}

const datasetPreviewRows = 20

// datasetPreview shows the first rows of one CSV file and the types they fit.
// The storage proxy bounds how much of the file is read.
func (s *Server) datasetPreview(w http.ResponseWriter, r *http.Request) {
	dataset, ok := s.authorizedDataset(w, r)
	if !ok {
		return
	}
	key := r.URL.Query().Get("key")
	if !dataset.holds(key) {
		writeError(w, 422, "invalid_request", "Object key is outside this dataset")
		return
	}
	if !strings.HasSuffix(strings.ToLower(key), ".csv") {
		writeError(w, 422, "unsupported_file", "Only CSV files have a table preview")
		return
	}
	if decision := s.authorizerFor(r).gate(r, policy.StorageRead, policy.BucketResource(dataset.Bucket)); !decision.Allowed {
		writeDenied(w, decision)
		return
	}
	var object storage.Preview
	switch storageJSON(r.Context(), "/object", url.Values{"bucket": {dataset.Bucket}, "key": {key}}, &object) {
	case "":
	case "not_found", "missing_bucket":
		writeError(w, 404, "not_found", "This file is no longer in the dataset")
		return
	default:
		writeError(w, 502, "storage_unreachable", "The file could not be read from storage. Check storage setup and bucket access.")
		return
	}
	table, err := tabular.ParseCSV([]byte(object.Content), object.Truncated, datasetPreviewRows)
	if err != nil {
		writeError(w, 422, "invalid_csv", "Cannot preview this file: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, table)
}

// holds reports whether key is an object under the dataset's prefix.
func (d projectDataset) holds(key string) bool {
	return key != "" && len(key) <= 1024 && strings.HasPrefix(key, d.Prefix) && !strings.Contains(key, "..")
}

// only drops entries outside one folder of the dataset, whatever the store
// answered.
func (d projectDataset) only(listing storage.Listing, folder string) storage.Listing {
	inside := func(key string) bool { return d.holds(key) && strings.HasPrefix(key, d.Prefix+folder) }
	kept := storage.Listing{Bucket: listing.Bucket, Prefix: listing.Prefix, Objects: []storage.Object{}, Prefixes: []string{}}
	for _, object := range listing.Objects {
		if inside(object.Key) {
			kept.Objects = append(kept.Objects, object)
		}
	}
	for _, prefix := range listing.Prefixes {
		if inside(prefix) {
			kept.Prefixes = append(kept.Prefixes, prefix)
		}
	}
	return kept
}

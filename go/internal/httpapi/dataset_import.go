package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"time"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/policy"
	"github.com/kiongahq/platform/internal/storage"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/internal/tabular"
)

const datasetImportKind = "dataset_import"

// datasetImport records one attempt to add a file. It is saved before the
// store is asked, so no file can arrive without a record. State is one of:
//   - started: the outcome was not recorded
//   - saved: the store confirmed the file
//   - refused: nothing was saved
//   - unknown: the store did not confirm it, so the file may be there
type datasetImport struct {
	ID        string    `json:"id"`
	DatasetID string    `json:"dataset_id"`
	ProjectID string    `json:"project_id"`
	Key       string    `json:"key"`
	Size      int       `json:"size"`
	SHA256    string    `json:"sha256"`
	Rows      int       `json:"rows"`
	State     string    `json:"state"`
	Actor     string    `json:"actor"`
	CreatedAt time.Time `json:"created_at"`
}

// Each import holds one whole file in memory, so only a few run at once.
var datasetImports = make(chan struct{}, 4)

// datasetImportTime bounds receiving one file. A variable so tests can shorten it.
var datasetImportTime = time.Minute

// Characters that every S3 store signs the same way, in folders and names.
var importName = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._ -]*/)*[A-Za-z0-9][A-Za-z0-9._ -]*\.[cC][sS][vV]$`)

// canImport is the one rule for adding files: a role that may write, and a
// policy that allows dataset:Import for this project and bucket.
func canImport(a *authorizer, dataset projectDataset) bool {
	return auth.Allowed(a.principal, http.MethodPost, "/api/v1/datasets") &&
		a.allowed(policy.DatasetImport, policy.DatasetBucketResource(dataset.ProjectID, dataset.Bucket))
}

// importDatasetFile adds one CSV file to a dataset. The body is the file. It
// checks the whole file first and never replaces an existing one.
func (s *Server) importDatasetFile(w http.ResponseWriter, r *http.Request) {
	dataset, ok := s.authorizedDataset(w, r)
	if !ok {
		return
	}
	resource := policy.DatasetBucketResource(dataset.ProjectID, dataset.Bucket)
	if decision := s.authorizerFor(r).gate(r, policy.DatasetImport, resource); !decision.Allowed {
		writeDenied(w, decision)
		return
	}
	name := r.URL.Query().Get("name")
	key := dataset.Prefix + name
	if !importName.MatchString(name) || !dataset.holds(key) {
		writeError(w, 422, "invalid_name", "Use a .csv file name with letters, digits, spaces, dots, dashes and underscores. It must start with a letter or digit.")
		return
	}
	select {
	case datasetImports <- struct{}{}:
		defer func() { <-datasetImports }()
	default:
		w.Header().Set("Retry-After", "10")
		writeError(w, 503, "busy", "Other files are being imported. Try again in a moment.")
		return
	}
	// The server's own limits are too short for a file on a slow connection.
	// The write limit also covers the store's answer.
	controller, now := http.NewResponseController(w), time.Now()
	for _, err := range []error{controller.SetReadDeadline(now.Add(datasetImportTime)), controller.SetWriteDeadline(now.Add(datasetImportTime + 65*time.Second))} {
		if err != nil && !errors.Is(err, http.ErrNotSupported) {
			writeError(w, 500, "internal", "The import could not start. Nothing was saved.")
			return
		}
	}
	content, err := io.ReadAll(http.MaxBytesReader(w, r.Body, storage.MaxImport))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeError(w, http.StatusRequestEntityTooLarge, "file_too_large", "The file is larger than 10 MiB. Nothing was saved. Split it, or put it in the bucket with your storage tools.")
		return
	}
	if err != nil {
		writeError(w, 400, "not_received", "The file was not received in full. Nothing was saved.")
		return
	}
	rows, err := tabular.CheckCSV(content)
	if err != nil {
		writeError(w, 422, "invalid_csv", "Nothing was saved: "+err.Error())
		return
	}
	sum := sha256.Sum256(content)
	record := datasetImport{
		ID: "imp-" + knowledgeID(), DatasetID: dataset.ID, ProjectID: dataset.ProjectID, Key: key, Size: len(content),
		SHA256: hex.EncodeToString(sum[:]), Rows: rows, State: "started", Actor: actor(r), CreatedAt: time.Now().UTC(),
	}
	save := func(state, action string) error {
		record.State = state
		_, err := store.UpdateDoc(s.store, datasetImportKind, record.ID, func(datasetImport, bool) (datasetImport, error) { return record, nil }, action, record.Actor)
		return err
	}
	if err := save("started", "dataset.import_started"); err != nil {
		writeError(w, 500, "internal", "The import could not be recorded. Nothing was saved.")
		return
	}
	// Once the store is asked, finish and record it even if the caller leaves.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 55*time.Second)
	defer cancel()
	problem := storagePut(ctx, dataset.Bucket, key, content)
	state, action := "refused", "dataset.import_refused"
	switch problem {
	case "":
		state, action = "saved", "dataset.imported"
	case "unconfirmed":
		state, action = "unknown", "dataset.import_unknown"
	}
	if err := save(state, action); err != nil {
		log.Printf("dataset import %s: outcome %s was not recorded", record.ID, state)
	}
	switch problem {
	case "":
		writeJSON(w, http.StatusCreated, record)
	case "unconfirmed":
		writeError(w, 502, "storage_unconfirmed", "Storage did not confirm the file, so it may or may not be saved. Check the file list before you try again.")
	case "exists":
		writeError(w, 409, "already_exists", "The dataset already has a file named "+name+". Choose another name. Nothing was replaced.")
	case "unsupported":
		writeError(w, 502, "storage_outdated", "The storage service is too old to accept files. Ask an administrator to update it. Nothing was saved.")
	default:
		writeError(w, 502, "storage_refused", "The object store did not accept the file. Nothing was saved. Ask an administrator to check storage setup and the bucket.")
	}
}

// storagePut asks the storage proxy to add an object. An empty answer means the
// store confirmed it, and "unconfirmed" that it may be there. Every other answer
// means nothing was written.
func storagePut(ctx context.Context, bucket, key string, content []byte) string {
	response, err := storageSend(ctx, http.MethodPut, "/object", url.Values{"bucket": {bucket}, "key": {key}}.Encode(), content)
	if err != nil {
		var refused *net.OpError
		if errors.As(err, &refused) && refused.Op == "dial" {
			return "unreachable" // The request never left.
		}
		return "unconfirmed"
	}
	defer func() { _ = response.Body.Close() }()
	var answer struct {
		Code string `json:"code"`
		Size int    `json:"size"`
	}
	decoded := json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&answer) == nil
	switch {
	case response.StatusCode == http.StatusMethodNotAllowed:
		return "unsupported" // A proxy from before imports.
	case response.StatusCode == http.StatusUnauthorized:
		return "access_denied" // The two services have different tokens.
	case !decoded:
		return "unconfirmed"
	case response.StatusCode == http.StatusCreated && answer.Size == len(content):
		return ""
	case answer.Code != "":
		return answer.Code
	}
	return "unconfirmed"
}

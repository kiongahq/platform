package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// endsWhen is a context that is cancelled as soon as ended says so.
type endsWhen struct {
	context.Context
	ended func() bool
}

func (e endsWhen) Err() error {
	if e.ended() {
		return context.Canceled
	}
	return nil
}

// The caller leaves while the file store saves a version. Until the new file
// is in place nothing may be saved; after that the answer is success.
func TestFileStoreDesignTransactionStopsBeforeTheFileIsReplaced(t *testing.T) {
	isLinked := func(a, b string) bool {
		first, firstErr := os.Stat(a)
		second, secondErr := os.Stat(b)
		return firstErr == nil && secondErr == nil && os.SameFile(first, second)
	}
	for name, test := range map[string]struct {
		// ended reports whether the caller has left, given the data file and
		// the last file that was flushed to disk.
		ended      func(path, flushed string) bool
		inCallback bool
		saved      bool
		keepsLast  bool
	}{
		"while the changes are prepared":     {inCallback: true, keepsLast: true},
		"while the new contents are written": {ended: func(path, flushed string) bool { return flushed == path+".tmp" }, keepsLast: true},
		"after the backup":                   {ended: func(path, flushed string) bool { return isLinked(path, path+".bak") || flushed == path+".bak" }},
		"after the file was replaced":        {ended: func(path, flushed string) bool { return flushed == filepath.Dir(path) }, saved: true},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state.json")
			db := New(path)
			put := func(docs DocumentUpdater, id string) error {
				_, err := docs.UpdateDocument("agent_version", id, func(json.RawMessage) (any, error) { return map[string]string{"id": id}, nil }, "agent_version.published", "tester")
				return err
			}
			if err := errors.Join(put(db, "first"), put(db, "second")); err != nil {
				t.Fatal(err)
			}
			read := func(path string) string {
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				return string(raw)
			}
			before, backup, audit := read(path), read(path+".bak"), len(db.Audit())

			flushed := ""
			original := syncFile
			syncFile = func(file *os.File) error { flushed = file.Name(); return original(file) }
			defer func() { syncFile = original }()
			left := false
			ctx := endsWhen{context.Background(), func() bool { return left || test.ended != nil && test.ended(path, flushed) }}
			err := db.WithDesign(ctx, "agd-1", func(tx DesignTx) error {
				if err := put(tx, "third"); err != nil {
					t.Error(err)
				}
				if test.inCallback {
					left = true
					_, getErr := tx.GetDocument("agent_version", "first")
					_, allErr := tx.AllDocuments("agent_version")
					for call, err := range map[string]error{"get": getErr, "list": allErr, "update": put(tx, "fourth"), "delete": tx.DeleteDocument("agent_version", "first", "x", "tester")} {
						if !errors.Is(err, context.Canceled) {
							t.Errorf("%s after the caller left: %v", call, err)
						}
					}
				}
				return nil
			})
			syncFile = original

			_, missing := db.GetDocument("agent_version", "third")
			if test.saved {
				if err != nil || missing != nil || read(path) == before || read(path+".bak") != before {
					t.Fatalf("the file was replaced, but the answer is %v (read: %v)", err, missing)
				}
				return
			}
			if !errors.Is(err, context.Canceled) || errors.Is(err, ErrCommitUncertain) {
				t.Errorf("got %v, want only that the caller left", err)
			}
			if !errors.Is(missing, ErrNotFound) || read(path) != before || len(db.Audit()) != audit {
				t.Errorf("the version was saved after the caller left (read: %v)", missing)
			}
			if test.keepsLast && read(path+".bak") != backup {
				t.Error("the backup of the last version was replaced for nothing")
			}
			if _, err := os.Stat(path + ".tmp"); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the unused file is still there: %v", err)
			}
			// Other writes are saved as before, also while that caller stays away.
			left = true
			if err := put(db, "fifth"); err != nil {
				t.Fatal(err)
			}
			if _, err := New(path).GetDocument("agent_version", "fifth"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

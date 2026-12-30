package storetest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/kiongahq/platform/internal/store"
)

type designStore interface {
	store.Documents
	store.DesignTransactions
}

// Designs runs the contract of DesignTransactions: all or nothing, one after
// the other for each design, and no wait that outlives its context.
func Designs(t *testing.T, docs designStore, design string) {
	t.Helper()
	const kind = "agent_version"
	background := context.Background()
	id := func(name string) string { return design + "-" + name }
	put := func(tx store.DesignTx, name string) error {
		_, err := store.UpdateDoc(tx, kind, id(name), func(sampleDoc, bool) (sampleDoc, error) { return sampleDoc{ID: id(name)}, nil }, "sample.saved", "tester")
		return err
	}
	stored := func(name string) bool {
		_, err := docs.GetDocument(kind, id(name))
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			t.Fatal(err)
		}
		return err == nil
	}

	if err := docs.WithDesign(background, design, func(tx store.DesignTx) error { return errors.Join(put(tx, "a"), put(tx, "b")) }); err != nil {
		t.Fatal(err)
	}
	refused := errors.New("refused")
	err := docs.WithDesign(background, design, func(tx store.DesignTx) error {
		if err := errors.Join(put(tx, "c"), tx.DeleteDocument(kind, id("a"), "sample.deleted", "tester")); err != nil {
			t.Error(err)
		}
		if _, err := tx.GetDocument(kind, id("c")); err != nil {
			t.Errorf("a transaction does not see its own write: %v", err)
		}
		if _, err := tx.GetDocument(kind, id("a")); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("a transaction does not see its own delete: %v", err)
		}
		return refused
	})
	if !errors.Is(err, refused) || !stored("a") || stored("c") {
		t.Fatalf("a failed transaction left changes: %v, a=%v, c=%v", err, stored("a"), stored("c"))
	}
	if err := docs.WithDesign(background, design, func(tx store.DesignTx) error {
		if err := tx.DeleteDocument("project", "p", "project.deleted", "tester"); err == nil || errors.Is(err, store.ErrNotFound) {
			t.Errorf("a design transaction reached another kind: %v", err)
		}
		if err := tx.DeleteDocument(kind, id("none"), "sample.deleted", "tester"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("delete a missing document: %v", err)
		}
		return tx.DeleteDocument(kind, id("a"), "sample.deleted", "tester")
	}); err != nil || stored("a") {
		t.Fatalf("delete: %v, a=%v", err, stored("a"))
	}

	// While one transaction is open, the next one waits, gives up with its
	// context, or sees what the first one saved.
	entered, next := make(chan bool, 1), make(chan error, 1)
	if err := docs.WithDesign(background, design, func(tx store.DesignTx) error {
		short, cancel := context.WithTimeout(background, 100*time.Millisecond)
		defer cancel()
		if err := docs.WithDesign(short, design, func(store.DesignTx) error { t.Error("two transactions of one design are open"); return nil }); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a wait that ran out of time: %v", err)
		}
		left, leave := context.WithCancel(background)
		time.AfterFunc(50*time.Millisecond, leave)
		if err := docs.WithDesign(left, design, func(store.DesignTx) error { t.Error("two transactions of one design are open"); return nil }); !errors.Is(err, context.Canceled) {
			t.Errorf("a wait whose caller left: %v", err)
		}
		go func() {
			next <- docs.WithDesign(background, design, func(tx store.DesignTx) error {
				_, err := tx.GetDocument(kind, id("d"))
				entered <- err == nil
				return err
			})
		}()
		select {
		case <-entered:
			t.Error("the next transaction did not wait")
		case <-time.After(100 * time.Millisecond):
		}
		return put(tx, "d")
	}); err != nil {
		t.Fatal(err)
	}
	if err := <-next; err != nil {
		t.Fatalf("the next transaction did not see the saved change: %v", err)
	}
}

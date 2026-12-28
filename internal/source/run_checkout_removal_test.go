package source_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/source"
)

func TestACancelledCheckoutRemovalLeavesOnlyRemains(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "run-a", "committed-source", "checkout"), 0o700); err != nil {
		t.Fatal(err)
	}
	runs, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := runs.Close(); err != nil {
			t.Error(err)
		}
	}()
	ctx := &cancelAfter{Context: t.Context(), left: 2}
	if err := source.RemoveRunCheckouts(ctx, runs, "run-a"); !errors.Is(err, context.Canceled) {
		t.Fatalf("removal returned %v, want a cancellation", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "run-a", "committed-source")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a half-deleted checkout keeps its published name: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "run-a", "revision-committed-source", "checkout")); err != nil {
		t.Errorf("removal went on after its cancellation: %v", err)
	}
	if err := source.RemoveRunCheckouts(t.Context(), runs, "run-a"); err != nil {
		t.Fatal(err)
	}
	if left, err := os.ReadDir(filepath.Join(dir, "run-a")); err != nil || len(left) != 0 {
		t.Errorf("the next removal left %v, %v", left, err)
	}
}

type cancelAfter struct {
	context.Context
	left int
}

func (c *cancelAfter) Err() error {
	if c.left--; c.left < 0 {
		return context.Canceled
	}
	return nil
}

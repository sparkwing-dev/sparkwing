package source_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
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

func TestCheckoutRemovalGoesOnPastAFailure(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"committed-source/a", "committed-source/b", "pipeline-source/c"} {
		if err := os.MkdirAll(filepath.Join(dir, "run-a", name), 0o700); err != nil {
			t.Fatal(err)
		}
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
	if err := source.RemoveRunCheckouts(&failOnce{Context: t.Context(), at: 3}, runs, "run-a"); !errors.Is(err, errRemoval) {
		t.Errorf("removal returned %v, want its first failure", err)
	}
	left, err := filepath.Glob(filepath.Join(dir, "run-a", "*", "*"))
	if want := []string{filepath.Join(dir, "run-a", "revision-committed-source", "a")}; err != nil || !slices.Equal(left, want) {
		t.Errorf("removal left %q, %v; want %q", left, err, want)
	}
}

var errRemoval = errors.New("removal failed")

type failOnce struct {
	context.Context
	at int
}

func (c *failOnce) Err() error {
	if c.at--; c.at == 0 {
		return errRemoval
	}
	return nil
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

func TestRemovalTakesARetrysStoredChoiceOfSource(t *testing.T) {
	f := newRetryFixture(t)
	f.read(t, "run-a", runspec.Lineage{RetryOf: "original"})
	runs, err := os.OpenRoot(f.options.RunRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := runs.Close(); err != nil {
			t.Error(err)
		}
	}()
	if ids, err := source.RunsWithCheckouts(runs); err != nil || !slices.Equal(ids, []string{"run-a"}) {
		t.Fatalf("runs to clean = %v, %v; want the retry that read its checkout in place", ids, err)
	}
	if err := source.RemoveRunCheckouts(t.Context(), runs, "run-a"); err != nil {
		t.Fatal(err)
	}
	if left, err := os.ReadDir(filepath.Join(f.options.RunRoot, "run-a")); err != nil || len(left) != 0 {
		t.Errorf("removal left %v, %v", left, err)
	}
}

//go:build !windows

package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/repos"
)

type plannedOps struct {
	execOps
	bumped *bool
	edit   func()
}

func (plannedOps) Dirty(string) (bool, error)         { return false, nil }
func (plannedOps) Pipelines(string) ([]string, error) { return []string{"gate"}, nil }
func (o plannedOps) Plan(_, pipeline string) (repos.Plan, error) {
	if *o.bumped && o.edit != nil {
		o.edit()
	}
	*o.bumped = true
	return repos.Plan{Pipeline: pipeline}, nil
}

func TestReposUpdateRestoresOnlyWhatItsBumpWrote(t *testing.T) {
	const (
		goMod     = "module fixture\n\ngo 1.26.0\n\nrequire github.com/sparkwing-dev/sparkwing/sparkwing v0.1.0\n"
		goSum     = "original checksums\n"
		bumpedMod = goMod + "// bumped\n"
		bumpedSum = goSum + "bumped checksums\n"
		edit      = "// edited beside the update\n"
	)
	appendTo := func(t *testing.T, path string) {
		t.Helper()
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			t.Error(err)
			return
		}
		_, err = file.WriteString(edit)
		if err := errors.Join(err, file.Close()); err != nil {
			t.Error(err)
		}
	}
	cases := []struct {
		name             string
		during           func(t *testing.T, root string, interrupt func())
		wantMod, wantSum string
		refused          bool
	}{
		{name: "nothing else edits", wantMod: goMod, wantSum: goSum},
		{name: "the update is interrupted", wantMod: goMod, wantSum: goSum, during: func(_ *testing.T, _ string, interrupt func()) { interrupt() }},
		{name: "go.mod is edited", wantMod: bumpedMod + edit, wantSum: bumpedSum, refused: true, during: func(t *testing.T, root string, _ func()) {
			appendTo(t, filepath.Join(root, ".sparkwing", "go.mod"))
		}},
		{name: "go.sum is edited", wantMod: bumpedMod, wantSum: bumpedSum + edit, refused: true, during: func(t *testing.T, root string, _ func()) {
			appendTo(t, filepath.Join(root, ".sparkwing", "go.sum"))
		}},
		{name: "a command holding the project edits go.mod", wantMod: bumpedMod + edit, wantSum: bumpedSum, refused: true, during: func(t *testing.T, root string, _ func()) {
			release := holdProject(t, root)
			ctx, released := t.Context(), make(chan struct{})
			t.Cleanup(func() { <-released })
			go func() {
				defer close(released)
				stacks := make([]byte, 1<<20)
				for !bytes.Contains(stacks[:runtime.Stack(stacks, true)], []byte("userconfig.flockWait(")) {
					select {
					case <-ctx.Done():
						return
					default:
						runtime.Gosched()
					}
				}
				appendTo(t, filepath.Join(root, ".sparkwing", "go.mod"))
				release()
			}()
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			sparkwingDir := filepath.Join(root, ".sparkwing")
			writeProjectFixture(t, sparkwingDir, map[string]string{"go.mod": goMod, "go.sum": goSum})
			bin := t.TempDir()
			script := "#!/bin/sh\ncase \"$1\" in\n  get) echo '// bumped' >> go.mod; echo 'bumped checksums' >> go.sum;;\nesac\n"
			if err := os.WriteFile(filepath.Join(bin, "go"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ops := plannedOps{execOps: execOps{ctx: ctx}, bumped: new(bool)}
			if tc.during != nil {
				ops.edit = func() { tc.during(t, root, cancel) }
			}

			verdicts := repos.UpdateFleet(ops, []repos.Repo{{Name: "app", Primary: root}}, repos.UpdateConfig{Target: "v0.2.0", Context: ctx})

			for name, want := range map[string]string{"go.mod": tc.wantMod, "go.sum": tc.wantSum} {
				if body, err := os.ReadFile(filepath.Join(sparkwingDir, name)); err != nil || string(body) != want {
					t.Errorf("%s = %q, %v; want %q", name, body, err, want)
				}
			}
			if len(verdicts) != 1 || strings.Contains(verdicts[0].Detail, "restore failed") != tc.refused {
				t.Errorf("verdicts = %+v, want the refused restore reported: %v", verdicts, tc.refused)
			}
		})
	}
}

package source_test

import (
	"path/filepath"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/source"
	"github.com/sparkwing-dev/sparkwing/internal/source/sourcetest"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func TestCommittedCheckoutHistoryAndTagsHaveLocalRemoteParity(t *testing.T) {
	for _, test := range []struct {
		name          string
		policy        nodewire.SourceSpec
		commits, tags string
	}{
		{"default", nodewire.SourceSpec{}, "1", ""},
		{"shallow without tags", nodewire.SourceSpec{Depth: new(1), Tags: new(false)}, "1", ""},
		{"depth two", nodewire.SourceSpec{Depth: new(2)}, "2", ""},
		{"full history with tags", nodewire.SourceSpec{FullHistory: new(true), Tags: new(true)}, "3", "v1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			owner, _ := sourcetest.Repository(t)
			for _, name := range []string{"second", "third"} {
				sourcetest.Write(t, filepath.Join(owner, name), name)
				sourcetest.Git(t, owner, "add", name)
				sourcetest.Git(t, owner, "commit", "-qm", name)
			}
			sourcetest.Git(t, owner, "tag", "v1", "HEAD~1")
			sha := sourcetest.Git(t, owner, "rev-parse", "HEAD")
			remote := "https://8.8.8.8/team/repo"
			sourcetest.Remote(t, map[string]string{remote: owner})
			for _, local := range []bool{false, true} {
				spec := source.Spec{RepoKey: "git:8.8.8.8/team/repo", RemoteURL: remote, SHA: sha, DefaultBranch: "trunk", CommittedCheckout: true, Checkout: runspec.CheckoutPolicy{Policy: test.policy}}
				if local {
					spec.RemoteURL, spec.LocalCheckout = "", owner
				}
				credential := source.Credential{Kind: "https", Host: "8.8.8.8", Username: "source", Secret: "private"}
				entry, err := source.PrepareCheckout(t.Context(), spec, source.Options{Workspace: t.TempDir(), Access: &access{credential: credential}, Base: procenv.Base{Local: true, Captured: sourcetest.Environment(t)}, BuildEnvironment: sourcetest.BuildEnvironment})
				if err != nil {
					t.Fatal(local, err)
				}
				checkout := entry.CheckoutDirectory()
				commits := sourcetest.Git(t, checkout, "rev-list", "--count", "HEAD")
				tags := sourcetest.Git(t, checkout, "tag", "--list")
				if err := entry.Close(); err != nil {
					t.Fatal(err)
				}
				if commits != test.commits || tags != test.tags {
					t.Fatalf("local=%t: commits=%s tags=%q, want %s %q", local, commits, tags, test.commits, test.tags)
				}
			}
			if shallow := sourcetest.Git(t, owner, "rev-parse", "--is-shallow-repository"); shallow != "false" {
				t.Fatal("acquisition changed the owner's repository")
			}
			if tags := sourcetest.Git(t, owner, "tag", "--list"); tags != "v1" {
				t.Fatalf("owner tags=%q", tags)
			}
		})
	}
}

func TestCommittedLocalCheckoutWithFullHistoryPreservesTheTrackedDefaultBranch(t *testing.T) {
	owner, baseline := sourcetest.Repository(t)
	const ref = "refs/remotes/origin/trunk"
	sourcetest.Write(t, filepath.Join(owner, "default"), "default")
	sourcetest.Git(t, owner, "add", "default")
	sourcetest.Git(t, owner, "commit", "-qm", "default")
	defaultTip := sourcetest.Git(t, owner, "rev-parse", "HEAD")
	sourcetest.Git(t, owner, "update-ref", ref, defaultTip)
	sourcetest.Git(t, owner, "switch", "--detach", baseline)
	sourcetest.Write(t, filepath.Join(owner, "feature"), "feature")
	sourcetest.Git(t, owner, "add", "feature")
	sourcetest.Git(t, owner, "commit", "-qm", "feature")
	tip := sourcetest.Git(t, owner, "rev-parse", "HEAD")

	entry, err := source.PrepareCheckout(t.Context(), source.Spec{
		RepoKey: "local:fixture", LocalCheckout: owner, SHA: tip, CommittedCheckout: true,
		Checkout: runspec.CheckoutPolicy{Policy: nodewire.SourceSpec{FullHistory: new(true)}},
	}, source.Options{
		Workspace: t.TempDir(), GitAccess: source.GitAccessOwner,
		Base: procenv.Base{Local: true, Captured: sourcetest.Environment(t)}, BuildEnvironment: sourcetest.BuildEnvironment,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := entry.Close(); err != nil {
			t.Error(err)
		}
	})
	checkout := entry.CheckoutDirectory()
	if got := sourcetest.Git(t, checkout, "rev-parse", ref); got != defaultTip {
		t.Fatalf("tracked default branch = %s, want %s", got, defaultTip)
	}
	if got := sourcetest.Git(t, checkout, "merge-base", "HEAD", "origin/trunk"); got != baseline {
		t.Fatalf("merge base = %s, want %s", got, baseline)
	}
	if got := sourcetest.Git(t, checkout, "rev-parse", "HEAD"); got != tip {
		t.Fatalf("selected commit = %s, want %s", got, tip)
	}
}

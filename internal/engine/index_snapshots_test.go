package engine

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/limits"
)

func TestSavedPolicyReplacesAllButThePreviousSnapshot(t *testing.T) {
	r, transport, key, policy, now := fixtureResolver(t)
	otherKey := testSigningKey(t)
	foreign, err := NewResolver(Config{TrustedKeys: signingKeys(otherKey), CacheDirectory: r.config.CacheDirectory})
	if err != nil {
		t.Fatal(err)
	}
	other, err := VerifyIndex(signPolicy(t, otherKey, policy), now, signingKeys(otherKey))
	if err != nil {
		t.Fatal(err)
	}
	if err := foreign.saveIndex(other); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(r.config.CacheDirectory, "policy")
	kept := snapshotNames(t, dir)
	for i := 1; i <= 4; i++ {
		policy.PublishedAt = now.Add(time.Duration(i) * time.Hour)
		transport.policy(t, key, policy)
		at := now.Add(time.Duration(i) * 2 * limits.VersionIndexRefresh)
		if result, err := r.Index(t.Context(), at); err != nil || result.Fallback {
			t.Fatalf("refresh %d = %+v, %v", i, result, err)
		}
	}
	for _, i := range []int{3, 4} {
		kept = append(kept, now.Add(time.Duration(i)*time.Hour).Format("20060102T150405"))
	}
	names := snapshotNames(t, dir)
	if len(names) != len(kept) || !slices.EqualFunc(names, kept, strings.HasPrefix) {
		t.Fatalf("snapshots = %q, want the foreign one and the newest two: %q", names, kept)
	}
	if result, err := r.Index(t.Context(), now.Add(10*limits.VersionIndexRefresh)); err != nil || result.Fallback {
		t.Fatalf("unchanged refresh = %+v, %v", result, err)
	}
	if again := snapshotNames(t, dir); !slices.Equal(again, names) {
		t.Fatalf("an unchanged refresh left %q, want %q", again, names)
	}
	if latest, err := r.loadIndex(now); err != nil || !latest.index.PublishedAt.Equal(policy.PublishedAt) {
		t.Fatalf("latest policy = %s, %v", latest.index.PublishedAt, err)
	}
}

func snapshotNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

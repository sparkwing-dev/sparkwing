package main

import (
	"crypto/ed25519"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/engine"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
)

const releasedVersions = `[[{"tag_name":"v0.67.0","published_at":"2026-10-01T00:00:00Z"},
 {"tag_name":"v0.68.2","published_at":"2026-10-31T01:55:48Z"},
 {"tag_name":"v0.68.1","draft":true}, {"tag_name":"v0.69.0-qa.1","prerelease":true}],
 [{"tag_name":"v0.66.5","published_at":"2026-09-01T00:00:00Z"}, {"tag_name":"v1.0.0"}]]`

func TestPublicIndexAddsOnlyTheDeclaredRelease(t *testing.T) {
	now := time.Date(2026, 10, 31, 2, 0, 0, 0, time.UTC)
	index, err := nextReleaseIndex(engine.VersionIndex{}, []byte(releasedVersions), "v0.68.2", now)
	if err != nil {
		t.Fatal(err)
	}
	if index.Latest != "v0.68.2" || len(index.Versions) != 1 {
		t.Fatalf("index = %+v", index)
	}
	for _, v := range index.Versions {
		if !v.SupportUntil.Equal(v.PublishedAt.AddDate(0, 12, 0)) {
			t.Fatal("support window is not based on release date")
		}
	}
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	dir := t.TempDir()
	if err := writeReleaseIndex(dir, index, key, []ed25519.PublicKey{key.Public().(ed25519.PublicKey)}, now); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(dir, "versions.json"))
	if err != nil {
		t.Fatal(err)
	}
	sig, err := os.ReadFile(filepath.Join(dir, "versions.json.sig"))
	if err != nil {
		t.Fatal(err)
	}
	verified, err := engine.VerifyIndex(engine.SignedIndex{Body: body, Signature: sig}, now, []ed25519.PublicKey{key.Public().(ed25519.PublicKey)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Evaluate(verified, "v0.68.2", now); err != nil {
		t.Fatal(err)
	}
	body[0] ^= 1
	if _, err := engine.VerifyIndex(engine.SignedIndex{Body: body, Signature: sig}, now, []ed25519.PublicKey{key.Public().(ed25519.PublicKey)}); err == nil {
		t.Fatal("accepted changed bytes")
	}
}

func TestPublicIndexRetainsPolicyAndDeletedReleaseHistory(t *testing.T) {
	now := time.Date(2026, 10, 31, 2, 0, 0, 0, time.UTC)
	published := now.AddDate(0, -2, 0)
	previous := engine.VersionIndex{
		Format: 1, PublishedAt: now.Add(-time.Hour), Latest: "v0.67.0",
		Minimum:  engine.Restriction{Version: "v0.67.0", Security: true, Reason: "security fix", AnnouncedAt: published, EffectiveAt: published},
		Revoked:  []engine.Restriction{{Version: "v0.66.0", Security: true, Reason: "unsafe", AnnouncedAt: published, EffectiveAt: published}},
		Versions: []engineid.VersionInfo{{Version: "v0.66.0", PublishedAt: published, SupportUntil: published.AddDate(0, 12, 0)}, {Version: "v0.67.0", PublishedAt: published, SupportUntil: published.AddDate(0, 12, 0)}},
	}
	index, err := nextReleaseIndex(previous, []byte(releasedVersions), "v0.68.2", now)
	if err != nil {
		t.Fatal(err)
	}
	if index.Minimum != previous.Minimum || index.Revoked[0] != previous.Revoked[0] || !reflect.DeepEqual(index.Versions[0], previous.Versions[0]) {
		t.Fatal("lost signed policy or release history")
	}
	if _, err := nextReleaseIndex(index, []byte(releasedVersions), "v0.67.0", now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
}

func TestPublicIndexFailsClosedOnIncompleteReleaseLookup(t *testing.T) {
	now := time.Now().UTC()
	for _, body := range []string{`[]`, `[null]`, `{}`, `[[]]`, `[[{"tag_name":"v0.68.2"}]]`, `[[{"tag_name":"v0.68.2","draft":true}]]`, `[[{"tag_name":"v0.68.2","published_at":"2099-01-01T00:00:00Z"}]]`} {
		if _, err := nextReleaseIndex(engine.VersionIndex{}, []byte(body), "v0.68.2", now); err == nil {
			t.Fatalf("accepted %s", body)
		}
	}
}

func TestMergeIndependentSDKEntries(t *testing.T) {
	index, err := engine.MergeSDKEntries(engine.VersionIndex{}, []byte(`[{"language":"typescript","version":"v0.1.0","protocol":2,"source_digest":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}]`))
	if err != nil || len(index.SDKs) != 1 {
		t.Fatalf("merge: %+v %v", index, err)
	}
	same, _ := json.Marshal(index.SDKs)
	unchanged, err := engine.MergeSDKEntries(index, same)
	if err != nil || len(unchanged.SDKs) != 1 {
		t.Fatalf("unchanged entry: %+v %v", unchanged, err)
	}
	entry := index.SDKs[0]
	entry.Protocol++
	changed, _ := json.Marshal([]engine.SDKRelease{entry})
	if _, err := engine.MergeSDKEntries(index, changed); err == nil {
		t.Fatal("SDK version mutation accepted")
	}
	entry = index.SDKs[0]
	entry.Version = "v0.2.0"
	changed, _ = json.Marshal([]engine.SDKRelease{entry})
	next, err := engine.MergeSDKEntries(index, changed)
	if err != nil || len(next.SDKs) != 2 || next.SDKs[0].Version != "v0.1.0" {
		t.Fatalf("new version lost history: %+v %v", next, err)
	}
}

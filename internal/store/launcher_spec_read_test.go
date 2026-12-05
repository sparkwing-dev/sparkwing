package store

import (
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

func TestLauncherSpecReadReusesOnlyMatchingPlaintext(t *testing.T) {
	var memo launcherSpecRead
	var spec runspec.Spec
	raw := []byte(`{"resolved":{"args":{"mode":"first"}}}`)
	changed := []byte(`{"resolved":{"args":{"mode":"second"}}}`)
	s := bindingStore(t)
	if err := memo.remember(s, "team", "run", raw, &spec); err != nil {
		t.Fatal(err)
	}
	if !memo.matches("team", "run", raw) ||
		memo.matches("other", "run", raw) ||
		memo.matches("team", "other", raw) ||
		memo.matches("team", "run", changed) {
		t.Fatal("cache must match exact team, run and stored bytes")
	}
	var out runspec.Spec
	if err := memo.take(s, "team", "run", changed, &out); err != nil || out.Resolved.Args["mode"] != "second" {
		t.Fatalf("changed document = %v, %v", out.Resolved.Args, err)
	}
	if err := memo.take(s, "team", "run", []byte(`{"resolved":123}`), new(runspec.Spec)); err == nil {
		t.Fatal("malformed document was accepted")
	}
	if err := memo.take(s, "team", "run", raw, &out); err != nil || out.Resolved.Args["mode"] != "first" {
		t.Fatalf("matching document = %v, %v", out.Resolved.Args, err)
	}
	out.Resolved.Args["mode"] = "mutated"
	if memo.matches("team", "run", raw) {
		t.Fatal("cache retained the returned spec")
	}
	if err := memo.take(s, "team", "run", raw, &out); err != nil || out.Resolved.Args["mode"] != "first" {
		t.Fatalf("next award shared the returned spec = %v, %v", out.Resolved.Args, err)
	}

	protected := runspec.Spec{Resolved: runspec.Resolved{Args: map[string]string{"mode": "sealed"}}}
	sealed, ok, err := encodeRunDocument(s.runEnvCipher, "team", "run", specArgumentsScope, protected, specArgumentSlots)
	if err != nil || !ok {
		t.Fatalf("encode spec: sealed=%v err=%v", ok, err)
	}
	if err := memo.remember(s, "team", "run", sealed, &out); err != nil || memo.matches("team", "run", sealed) {
		t.Fatalf("sealed spec was retained or failed to decode: %v", err)
	}
}

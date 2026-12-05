package store

import (
	"bytes"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

func TestLauncherSpecReadReusesOnlyMatchingPlaintext(t *testing.T) {
	var memo launcherSpecRead
	var spec runspec.Spec
	raw := []byte(`{"resolved":{"args":{"mode":"first"}}}`)
	changed := []byte(`{"resolved":{"args":{"mode":"second"}}}`)
	s := bindingStore(t)
	input := bytes.Clone(raw)
	if err := memo.remember(s, "team", "run", input, &spec); err != nil {
		t.Fatal(err)
	}
	input[0] = '['
	if !memo.matches("team", "run", raw) ||
		memo.matches("team", "run", input) ||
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
	var second runspec.Spec
	if err := memo.take(s, "team", "run", raw, &second); err != nil || second.Resolved.Args["mode"] != "first" {
		t.Fatalf("next award shared the returned spec = %v, %v", second.Resolved.Args, err)
	}
	for _, invalid := range []string{`{"resolved":123}`, `{"sealed_arguments":42}`} {
		if err := memo.remember(s, "team", "run", raw, new(runspec.Spec)); err != nil {
			t.Fatal(err)
		}
		if err := memo.remember(s, "team", "run", []byte(invalid), new(runspec.Spec)); err == nil || memo.matches("team", "run", raw) {
			t.Fatalf("invalid spec was accepted or left an old entry: %v", err)
		}
	}
}

func TestLauncherSnapshotSpecsDoNotShareMutableFields(t *testing.T) {
	s, demand, _, _ := launcherSnapshotFixture(t, capability.UnitNode)
	rewriteSchemaExec(t, s.db, `INSERT INTO nodes(team,run_id,node_id,status,ready_at,spec_json,execution_json) SELECT team,run_id,'sibling','pending',1,spec_json,execution_json FROM nodes WHERE node_id='job'`)
	demand.Target.NodeID = "sibling"
	if _, err := s.AsOperator().ClaimUnit(t.Context(), demand); err != nil {
		t.Fatal(err)
	}
	plain := []byte(`{"resolved":{"args":{"mode":"plain"}}}`)
	protected := runspec.Spec{Resolved: runspec.Resolved{Args: map[string]string{"mode": "sealed"}}}
	sealed, ok, err := encodeRunDocument(s.runEnvCipher, "a", "run", specArgumentsScope, protected, specArgumentSlots)
	if err != nil || !ok {
		t.Fatalf("encode spec: sealed=%v err=%v", ok, err)
	}
	var memo launcherSpecRead
	if err := memo.remember(s, "a", "run", plain, new(runspec.Spec)); err != nil {
		t.Fatal(err)
	}
	if err := memo.remember(s, "a", "run", sealed, new(runspec.Spec)); err != nil || memo.matches("a", "run", sealed) || memo.matches("a", "run", plain) {
		t.Fatalf("sealed spec was retained or left an old entry: %v", err)
	}
	root := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: demand.CapabilityPrefix}
	for _, tc := range []struct {
		mode string
		raw  []byte
	}{{"plain", plain}, {"sealed", sealed}} {
		t.Run(tc.mode, func(t *testing.T) {
			rewriteSchemaExec(t, s.db, `UPDATE runs SET spec_json=?,spec_hash='spec',sealed_at=1,plan_json=?,plan_hash='plan' WHERE team='a' AND id='run'`, tc.raw, []byte(`{}`))
			awards, _, err := s.AsOperator().ReconcileLauncherAwards(t.Context(), root, nil, nil, nil, nil, nil)
			if err != nil || len(awards) != 2 {
				t.Fatalf("reconcile returned %d awards: %v", len(awards), err)
			}
			for _, award := range awards {
				if award.Failure != nil || award.Run.Spec == nil || award.Run.Spec.Resolved.Args["mode"] != tc.mode {
					t.Fatalf("award lost its accepted spec: %v", award.Failure)
				}
			}
			awards[0].Run.Spec.Resolved.Args["mode"] = "mutated"
			if awards[1].Run.Spec.Resolved.Args["mode"] != tc.mode {
				t.Fatal("returned sibling awards share spec arguments")
			}
		})
	}
}

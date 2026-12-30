package admission

import "testing"

func TestProvesOwnerNeedsTheTokenOfThatRunsOwnLease(t *testing.T) {
	l := testLedger(t, 4, 0)
	parent := mustGrant(t, l, Request{ID: "parent-run", Cores: 1})

	if !l.ProvesOwner(parent.Token, "parent-run") {
		t.Fatal("the lease's own request could not prove ownership with its token")
	}
	if l.ProvesOwner(parent.Token, "unrelated-run") {
		t.Fatal("a run outside the lease proved ownership")
	}
	if l.ProvesOwner("not-a-token", "parent-run") {
		t.Fatal("an unknown token proved ownership")
	}
	child := mustGrant(t, l, Request{ID: "child-run", OwnerID: "parent-run", Cores: 1})
	if !l.ProvesOwner(child.Token, "child-run") || !l.ProvesOwner(child.Token, "parent-run") {
		t.Fatal("an owned lease could not prove both its own request and its owner")
	}
	mustRelease(t, l, parent.ID)
	if l.ProvesOwner(parent.Token, "parent-run") {
		t.Fatal("a released lease still proved ownership")
	}
}

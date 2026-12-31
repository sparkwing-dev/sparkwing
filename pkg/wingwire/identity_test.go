package wingwire

import (
	"fmt"
	"testing"
	"testing/quick"
)

func TestHolderReferencesKeepRunIdentity(t *testing.T) {
	if err := quick.Check(func(number uint64, node string) bool {
		run := fmt.Sprintf("run-%x", number)
		for _, ref := range []HolderRef{HolderRef(run), NodeHostParticipant(run, node)} {
			if ref.RunID() != RunID(run) {
				return false
			}
		}
		return true
	}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestNodeHostPartsDecodesOnlyParticipants(t *testing.T) {
	type decoded struct {
		run  RunID
		node string
		ok   bool
	}
	remote := RemoteRunID("https://one.example", "run")
	for _, tc := range []struct {
		name string
		ref  HolderRef
		want decoded
	}{
		{"node", NodeHostParticipant("run", "build/shard-1"), decoded{"run", "build/shard-1", true}},
		{"empty node", NodeHostParticipant("run", ""), decoded{"run", "", true}},
		{"node of a remote run", NodeHostParticipant(string(remote), "job"), decoded{remote, "job", true}},
		{"run", "run", decoded{}},
		{"no run", "/node-host/am9i", decoded{}},
		{"undecodable node", "run/node-host/!", decoded{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got decoded
			got.run, got.node, got.ok = tc.ref.NodeHostParts()
			if got != tc.want {
				t.Fatalf("NodeHostParts(%q) = %+v, want %+v", tc.ref, got, tc.want)
			}
		})
	}
}

package store

import (
	"reflect"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func TestNodeArtifactSourcesSelectEachDeclaredProducerOnce(t *testing.T) {
	s, _, _, _ := resultFixture(t)
	for _, id := range []string{"first", "second", "unrelated", "consumer"} {
		rewriteSchemaExec(t, s.db, `INSERT INTO nodes(team,run_id,node_id,status,spec_json,execution_json,manifest_record,outcome,finished_at) VALUES ('a','run',?,'done',?,?,?,'success',1)`, id, []byte(`{}`), []byte(`{}`), []byte(`{}`))
	}
	tx, err := s.beginCommittedReadTx(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOrLog(tx)
	var consumes []nodewire.ArtifactInput
	for _, producer := range []string{"first", "", "consumer", "second", "first", "absent"} {
		consumes = append(consumes, nodewire.ArtifactInput{Producer: producer})
	}
	got, err := readNodeArtifactSourcesTx(t.Context(), tx, "a", runspec.NodeRef{RunID: "run", NodeID: "consumer"}, consumes)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]blob.RecordKey{"first": {}, "second": {}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("sources = %v, want %v", got, want)
	}
}

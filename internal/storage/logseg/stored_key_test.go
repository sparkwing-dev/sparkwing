package logseg

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

// Logs stored before a job's directory name was hashed sit under the escaped name for as long as they are retained.
func TestCommittedReadsOpenLogsStoredUnderTheEscapedJobName(t *testing.T) {
	long := strings.Repeat("a", 300)
	attempt := keySubject("acme", "run-1", "Build/Linux", 2, 7)
	eval := ownerSubject(blob.LogEval)
	eval.Unit.Source.NodeID = "Build/Linux"
	for name, tc := range map[string]struct {
		subject         blob.LogSubject
		escaped, hashed string
	}{
		"job attempt": {attempt, "logs/r90/teams/acme/runs/run-1/jobs/Build_2fLinux/a2-g7/", "logs/r90/teams/acme/runs/run-1/jobs/_h"},
		"eval unit":   {eval, "logs/r90/teams/acme/runs/run-1/units/eval/Build_2fLinux/s5-g3/", "logs/r90/teams/acme/runs/run-1/units/eval/_h"},
		"long name":   {keySubject("acme", "run-1", long, 2, 7), "logs/r90/teams/acme/runs/run-1/jobs/" + long + "/a2-g7/", "logs/r90/teams/acme/runs/run-1/jobs/_h"},
	} {
		for _, from := range []int{0, 1, 3} {
			t.Run(name+"/hashed from segment "+string(rune('1'+from)), func(t *testing.T) {
				r, f, objects, want := committedFixture(t, tc.subject)
				if key := f.view.Segments[0].ObjectKey; !strings.HasPrefix(key, tc.hashed) {
					t.Fatalf("new key = %q, want prefix %q", key, tc.hashed)
				}
				for i := range f.view.Segments[:from] {
					moveSegment(t, objects, &f.view.Segments[i], blob.LogSegmentKey(tc.escaped, i+1))
				}
				var out bytes.Buffer
				result, err := r.Read(t.Context(), runstate.Actor{}, blob.LogReadRequest{Subject: tc.subject}, &out)
				if err != nil || !result.Complete || out.String() != want {
					t.Fatalf("read = %+v, %v, %q; want %q", result, err, out.String(), want)
				}
			})
		}
	}
}

func TestCommittedReadsRefuseKeysOutsideTheStream(t *testing.T) {
	subject := keySubject("acme", "run-1", "Build", 2, 7)
	for name, key := range map[string]string{
		"case variant of the job": "logs/r90/teams/acme/runs/run-1/jobs/build/a2-g7/seg-000002.ndjson.gz",
		"another job":             "logs/r90/teams/acme/runs/run-1/jobs/deploy/a2-g7/seg-000002.ndjson.gz",
		"another run":             "logs/r90/teams/acme/runs/run-2/jobs/Build/a2-g7/seg-000002.ndjson.gz",
		"another attempt":         "logs/r90/teams/acme/runs/run-1/jobs/Build/a1-g7/seg-000002.ndjson.gz",
		"another segment":         "logs/r90/teams/acme/runs/run-1/jobs/Build/a2-g7/seg-000003.ndjson.gz",
		"another retention class": "logs/r30/teams/acme/runs/run-1/jobs/Build/a2-g7/seg-000002.ndjson.gz",
	} {
		t.Run(name, func(t *testing.T) {
			r, f, objects, _ := committedFixture(t, subject)
			moveSegment(t, objects, &f.view.Segments[1], key)
			var out bytes.Buffer
			result, err := r.Read(t.Context(), runstate.Actor{}, blob.LogReadRequest{Subject: subject}, &out)
			if !errors.Is(err, blob.ErrIntegrity) || result.Bytes != 0 || out.Len() != 0 || objects.getCount() != 0 {
				t.Fatalf("read = %+v, %v, %q after %d object reads; want a refusal before any read", result, err, out.String(), objects.getCount())
			}
		})
	}
}

func moveSegment(t *testing.T, objects *memObjects, segment *runstate.Segment, key string) {
	t.Helper()
	objects.mu.Lock()
	defer objects.mu.Unlock()
	body, ok := objects.objs[segment.ObjectKey]
	if !ok {
		t.Fatalf("no object at %s", segment.ObjectKey)
	}
	delete(objects.objs, segment.ObjectKey)
	objects.objs[key], segment.ObjectKey = body, key
}

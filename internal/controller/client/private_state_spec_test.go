package client

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

func specSnapshotBodies(t *testing.T) (full, omitted string) {
	t.Helper()
	snapshot := runstate.RunSnapshot{Run: runstate.RunRow{Execution: runstate.Execution{ID: "run", StateSeq: 3, Spec: &runspec.Spec{Version: 1, Hash: "spec-1", Resolved: runspec.Resolved{Args: map[string]string{"target": "production"}}}}}}
	withSpec, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	snapshot.Run.Spec = nil
	withoutSpec, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	return string(withSpec), string(withoutSpec)
}

// perf: an owner names the spec it holds on every snapshot read after its first, and fills in a
// spec the controller left out; a controller that ignores the name sends the spec as before.
func TestSnapshotReadsNameTheHeldSpecAndFillItInWhenLeftOut(t *testing.T) {
	full, omitted := specSnapshotBodies(t)
	for name, omits := range map[string]bool{"controller omits": true, "controller sends every spec": false} {
		t.Run(name, func(t *testing.T) {
			var sent []string
			c := restartStateClient(t, func(r *http.Request) (*http.Response, error) {
				sent = append(sent, r.Header.Get(localhostwire.SpecHeldHeader))
				if omits && r.Header.Get(localhostwire.SpecHeldHeader) == "spec-1" {
					response := engineResponse(http.StatusOK, omitted)
					response.Header.Set(localhostwire.SpecOmittedHeader, "spec-1")
					return response, nil
				}
				return engineResponse(http.StatusOK, full), nil
			})
			first, err := c.ReadSnapshot(t.Context(), "run")
			if err != nil {
				t.Fatal(err)
			}
			second, err := c.ReadSnapshot(t.Context(), "run")
			if err != nil {
				t.Fatal(err)
			}
			held, _, modified, err := c.WaitSnapshot(t.Context(), "run", "v0", localhostwire.MaxSnapshotWait)
			if err != nil || !modified {
				t.Fatalf("held read: modified %v: %v", modified, err)
			}
			if want := []string{"", "spec-1", "spec-1"}; !reflect.DeepEqual(sent, want) {
				t.Fatalf("sent held specs %q, want %q", sent, want)
			}
			for _, snapshot := range []runstate.RunSnapshot{second, held} {
				if !reflect.DeepEqual(snapshot, first) || localhostwire.SnapshotVersion(snapshot) != localhostwire.SnapshotVersion(first) {
					t.Fatalf("a read after the first differs from it: %+v", snapshot.Run.Spec)
				}
			}
		})
	}
}

// safety: a controller may leave out only the spec this owner named, so any other omission is
// refused rather than read as a run without a spec.
func TestSnapshotReadRefusesALeftOutSpecItDoesNotHold(t *testing.T) {
	full, omitted := specSnapshotBodies(t)
	for name, answer := range map[string]struct {
		first       bool
		omittedHash string
		body        string
	}{
		"left out before any was held": {first: true, omittedHash: "spec-1", body: omitted},
		"left out another spec":        {omittedHash: "spec-2", body: omitted},
		"named as left out but sent":   {omittedHash: "spec-1", body: full},
	} {
		t.Run(name, func(t *testing.T) {
			reads := 0
			c := restartStateClient(t, func(*http.Request) (*http.Response, error) {
				reads++
				if reads == 1 && !answer.first {
					return engineResponse(http.StatusOK, full), nil
				}
				response := engineResponse(http.StatusOK, answer.body)
				response.Header.Set(localhostwire.SpecOmittedHeader, answer.omittedHash)
				return response, nil
			})
			if !answer.first {
				if _, err := c.ReadSnapshot(t.Context(), "run"); err != nil {
					t.Fatal(err)
				}
			}
			if snapshot, err := c.ReadSnapshot(t.Context(), "run"); err == nil {
				t.Fatalf("read a snapshot with spec %+v from an omission it did not ask for", snapshot.Run.Spec)
			}
		})
	}
}

// safety: the held spec stays private: a caller changing a snapshot's spec, whether it arrived in
// full or was filled in, never changes what a later omitted read hands back.
func TestHeldSpecCannotBeChangedThroughASnapshot(t *testing.T) {
	full, omitted := specSnapshotBodies(t)
	c := restartStateClient(t, func(r *http.Request) (*http.Response, error) {
		if r.Header.Get(localhostwire.SpecHeldHeader) == "spec-1" {
			response := engineResponse(http.StatusOK, omitted)
			response.Header.Set(localhostwire.SpecOmittedHeader, "spec-1")
			return response, nil
		}
		return engineResponse(http.StatusOK, full), nil
	})
	first, err := c.ReadSnapshot(t.Context(), "run")
	if err != nil {
		t.Fatal(err)
	}
	want := *deepCopy(first.Run.Spec)
	first.Run.Spec.Resolved.Args["target"] = "changed"
	second, err := c.ReadSnapshot(t.Context(), "run")
	if err != nil {
		t.Fatal(err)
	}
	second.Run.Spec.Resolved.Args["target"] = "changed again"
	third, err := c.ReadSnapshot(t.Context(), "run")
	if err != nil || !reflect.DeepEqual(*third.Run.Spec, want) {
		t.Fatalf("the held spec changed through a snapshot: %+v: %v", third.Run.Spec.Resolved.Args, err)
	}
}

// safety: an answer naming another run is refused before it can replace the held spec, on the
// unheld and the held read alike.
func TestForeignSnapshotNeverReplacesTheHeldSpec(t *testing.T) {
	full, omitted := specSnapshotBodies(t)
	foreign := strings.Replace(strings.Replace(full, `"ID":"run"`, `"ID":"other"`, 1), `"spec-1"`, `"spec-2"`, 1)
	for name, held := range map[string]bool{"unheld read": false, "held read": true} {
		t.Run(name, func(t *testing.T) {
			reads := 0
			var named []string
			c := restartStateClient(t, func(r *http.Request) (*http.Response, error) {
				reads++
				named = append(named, r.Header.Get(localhostwire.SpecHeldHeader))
				switch reads {
				case 1:
					return engineResponse(http.StatusOK, full), nil
				case 2:
					return engineResponse(http.StatusOK, foreign), nil
				}
				response := engineResponse(http.StatusOK, omitted)
				response.Header.Set(localhostwire.SpecOmittedHeader, "spec-1")
				return response, nil
			})
			if _, err := c.ReadSnapshot(t.Context(), "run"); err != nil {
				t.Fatal(err)
			}
			var err error
			if held {
				_, _, _, err = c.WaitSnapshot(t.Context(), "run", "v0", localhostwire.MaxSnapshotWait)
			} else {
				_, err = c.ReadSnapshot(t.Context(), "run")
			}
			if err == nil {
				t.Fatal("a snapshot of another run was accepted")
			}
			snapshot, err := c.ReadSnapshot(t.Context(), "run")
			if err != nil || snapshot.Run.Spec == nil || snapshot.Run.Spec.Hash != "spec-1" || named[2] != "spec-1" {
				t.Fatalf("after a refused foreign answer the owner named %q and read %+v: %v", named[2], snapshot.Run.Spec, err)
			}
		})
	}
}

func TestDeepCopySharesNothingMutable(t *testing.T) {
	type inner struct {
		Values []string
		Table  map[string][]int
	}
	type outer struct {
		Name    string
		Inner   *inner
		List    []inner
		Raw     json.RawMessage
		Any     any
		private []string
	}
	original := &outer{Name: "a", Inner: &inner{Values: []string{"x"}, Table: map[string][]int{"k": {1}}}, List: []inner{{Values: []string{"y"}}}, Raw: json.RawMessage(`{"a":1}`), Any: map[string]string{"m": "n"}, private: []string{"p"}}
	copied := deepCopy(original)
	if !reflect.DeepEqual(copied, original) {
		t.Fatalf("copy %+v differs from %+v", copied, original)
	}
	copied.Inner.Values[0], copied.Inner.Table["k"][0], copied.List[0].Values[0], copied.Raw[2] = "changed", 9, "changed", 'b'
	copied.Any.(map[string]string)["m"] = "changed"
	if original.Inner.Values[0] != "x" || original.Inner.Table["k"][0] != 1 || original.List[0].Values[0] != "y" || string(original.Raw) != `{"a":1}` || original.Any.(map[string]string)["m"] != "n" {
		t.Fatalf("changing the copy changed the original: %+v", original)
	}
}

func BenchmarkHeldSpecCopy(b *testing.B) {
	jobs := map[string]runspec.JobExecutionSettings{}
	for i := range 812 {
		var settings runspec.JobExecutionSettings
		if err := json.Unmarshal([]byte(strings.ReplaceAll(`{"concurrency":[],"timeout":{"set":true,"value":120100000000,"origin":{"layer":"pipeline_code","file":"","key":"jobs.JOB.job.timeout"}},"no_progress_timeout":{"set":true,"value":0,"origin":{"layer":"default","file":"","key":"job.no_progress_timeout"}},"approval_wait":{"set":false,"value":0,"origin":{"layer":"","file":"","key":""}},"retry":{"set":true,"value":0,"origin":{"layer":"default","file":"","key":"job.retry"}},"retry_backoff":{"set":true,"value":0,"origin":{"layer":"default","file":"","key":"job.retry_backoff"}},"memo_ttl":{"set":false,"value":0,"origin":{"layer":"","file":"","key":""}},"requires":{"set":true,"value":[],"origin":{"layer":"default","file":"","key":"requires"}},"prefers":{"set":true,"value":[],"origin":{"layer":"default","file":"","key":"prefers"}},"cores":1}`, "JOB", fmt.Sprint("leaf-", i))), &settings); err != nil {
			b.Fatal(err)
		}
		jobs[fmt.Sprint("leaf-", i)] = settings
	}
	spec := &runspec.Spec{Hash: "spec", Resolved: runspec.Resolved{Settings: runspec.ExecutionSettings{Jobs: jobs}}}
	raw, err := json.Marshal(spec)
	if err != nil {
		b.Fatal(err)
	}
	b.Run("copy", func(b *testing.B) {
		for b.Loop() {
			deepCopy(spec)
		}
	})
	b.Run("decode", func(b *testing.B) {
		for b.Loop() {
			if err := json.Unmarshal(raw, new(runspec.Spec)); err != nil {
				b.Fatal(err)
			}
		}
	})
}

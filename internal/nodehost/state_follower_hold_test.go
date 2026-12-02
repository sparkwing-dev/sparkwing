package nodehost

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
)

type heldCall struct {
	after string
	at    time.Time
}

func holdFollower(t *testing.T, window time.Duration, read func(after string) (store.RunSnapshot, string, bool, error)) ([]heldCall, error) {
	t.Helper()
	var calls []heldCall
	f := stateFollower{
		Store: followerReader{snapshot: func(context.Context, string) (store.RunSnapshot, error) {
			t.Fatal("held wait polled the store")
			return store.RunSnapshot{}, nil
		}},
		Subscribe: func(context.Context, string) (stateSubscription, error) {
			t.Fatal("held wait subscribed to a poll")
			return stateSubscription{}, nil
		},
		Hold: func(ctx context.Context, run, after string) (store.RunSnapshot, string, bool, error) {
			if run != "run" {
				t.Fatalf("held read named %q", run)
			}
			calls = append(calls, heldCall{after, time.Now()})
			return read(after)
		},
	}
	ctx, cancel := context.WithTimeout(t.Context(), window)
	defer cancel()
	err := f.wait(ctx, followerSnapshot())
	return calls, err
}

func TestOwnerWaitSendsOneHeldReadPerBoundWhileNothingChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls, err := holdFollower(t, time.Minute, func(after string) (store.RunSnapshot, string, bool, error) {
			// hack: the controller holds past the caller's end; the follower must not ask again.
			time.Sleep(localhostwire.MaxSnapshotWait)
			return store.RunSnapshot{}, after, false, nil
		})
		if !errors.Is(err, context.DeadlineExceeded) || len(calls) != 3 {
			t.Fatalf("idle minute sent %d held reads (want 3): %v", len(calls), err)
		}
		if want := localhostwire.SnapshotVersion(followerSnapshot().ExecutionSnapshot()); calls[0].after != want {
			t.Fatalf("first held read waited after %q, want the owner's version %q", calls[0].after, want)
		}
	})
}

func TestOwnerWaitReturnsOnTheHeldChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		calls, err := holdFollower(t, time.Minute, func(string) (store.RunSnapshot, string, bool, error) {
			time.Sleep(3 * time.Second)
			changed := followerSnapshot()
			changed.Nodes[0].OwnerExecution = &runstate.OwnerExecution{Allowed: true}
			return changed, "changed", true, nil
		})
		if err != nil || len(calls) != 1 || time.Since(started) != 3*time.Second {
			t.Fatalf("held change: calls=%d after %s: %v", len(calls), time.Since(started), err)
		}
	})
}

func TestOwnerWaitPacesAControllerThatAnswersAtOnce(t *testing.T) {
	for _, test := range []struct {
		name   string
		answer func(string) (store.RunSnapshot, string, bool, error)
		gap    time.Duration
		most   int
	}{
		// hack: a controller that ignores the condition is polled as often as before reads were held.
		{"ignores the condition", func(string) (store.RunSnapshot, string, bool, error) { return followerSnapshot(), "", true, nil }, stateFollowMax, 121},
		// hack: one that answers unchanged at once holds no more reads, so the owner backs off further.
		{"holds no more reads", func(after string) (store.RunSnapshot, string, bool, error) {
			return store.RunSnapshot{}, after, false, nil
		}, unheldSnapshotPace, 31},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				calls, err := holdFollower(t, time.Minute, test.answer)
				if !errors.Is(err, context.DeadlineExceeded) || len(calls) > test.most {
					t.Fatalf("an immediate controller drew %d reads in a minute, want at most %d: %v", len(calls), test.most, err)
				}
				for i := 1; i < len(calls); i++ {
					if gap := calls[i].at.Sub(calls[i-1].at); gap < test.gap {
						t.Fatalf("reads %d and %d were %s apart, want at least %s", i-1, i, gap, test.gap)
					}
				}
			})
		})
	}
}

func TestOwnerWaitAdoptsTheControllersVersion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls, _ := holdFollower(t, 2*time.Second, func(after string) (store.RunSnapshot, string, bool, error) {
			// hack: an unchanged snapshot under another version, as from a controller that digests differently.
			return followerSnapshot(), "controller-version", true, nil
		})
		if len(calls) < 2 || calls[1].after != "controller-version" {
			t.Fatalf("second held read did not wait after the controller's version: %+v", calls)
		}
	})
}

func TestOwnerWaitEndsOnAHeldReadFailure(t *testing.T) {
	refused := errors.New("authority has ended")
	calls, err := holdFollower(t, time.Minute, func(string) (store.RunSnapshot, string, bool, error) {
		return store.RunSnapshot{}, "", false, refused
	})
	if !errors.Is(err, refused) || len(calls) != 1 {
		t.Fatalf("failure: calls=%d err=%v", len(calls), err)
	}
	_, err = holdFollower(t, time.Minute, func(string) (store.RunSnapshot, string, bool, error) {
		regressed := followerSnapshot()
		regressed.Run.StateSeq--
		return regressed, "regressed", true, nil
	})
	if err == nil {
		t.Fatal("a regressed held answer was accepted")
	}
}

// The digest an owner sends must change exactly when the follower would act on a snapshot.
func TestSnapshotVersionChangesExactlyWhenTheOwnerActs(t *testing.T) {
	for mode, acts := range map[string]bool{
		"run": true, "job": true, "new job": true, "empty expansion": true, "failed expansion": true,
		"accepted empty plan": true, "execution permission": true, "reordered jobs": false, "store clock": false, "lease": false,
	} {
		t.Run(mode, func(t *testing.T) {
			before, current := followerSnapshot(), followerSnapshot()
			switch mode {
			case "run":
				current.Run.StateSeq++
			case "job":
				current.Nodes[0].StateSeq++
			case "new job":
				current.Nodes = append(current.Nodes, runstate.NodeRow{Ref: runspec.NodeRef{RunID: "run", NodeID: "generated"}})
			case "empty expansion":
				current.Expansions = []runstate.AcceptedExpansionRow{{Source: current.Nodes[0].Ref, BodyHash: "empty"}}
			case "failed expansion":
				before.Nodes[0].Expansion, current.Nodes[0].Expansion = runstate.ExpansionExpected, runstate.ExpansionFailed
			case "accepted empty plan":
				current.Run.Spec, current.Run.PlanHash = &runspec.Spec{Hash: "accepted"}, "empty-plan"
			case "execution permission":
				current.Nodes[0].OwnerExecution = &runstate.OwnerExecution{Allowed: true}
			case "reordered jobs":
				current.Nodes[0], current.Nodes[1] = current.Nodes[1], current.Nodes[0]
			case "store clock":
				current.StoreNow = time.Unix(60, 0)
			case "lease":
				expires := time.Unix(90, 0)
				current.Nodes[0].LeaseExpiresAt = &expires
			}
			previous, err := snapshotVersion(before)
			if err != nil {
				t.Fatal(err)
			}
			next, err := snapshotVersion(current)
			if err != nil {
				t.Fatal(err)
			}
			changed, err := next.after(previous)
			if err != nil || changed != acts {
				t.Fatalf("follower acts = %v %v, want %v", changed, err, acts)
			}
			if digestChanged := localhostwire.SnapshotVersion(before.ExecutionSnapshot()) != localhostwire.SnapshotVersion(current.ExecutionSnapshot()); digestChanged != acts {
				t.Fatalf("version changed = %v, want %v", digestChanged, acts)
			}
		})
	}
}

func TestOwnerWaitPacesAnAnswerThatRepeatsItsRowCursor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var warnings bytes.Buffer
		logger := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&warnings, nil)))
		defer slog.SetDefault(logger)
		before := followerSnapshot()
		before.OwnerRows.Version = "rows1.baseline"
		started := time.Now()
		var calls []time.Time
		f := stateFollower{noProgressWarning: new(sync.Once), Hold: func(_ context.Context, _, after string) (store.RunSnapshot, string, bool, error) {
			if after != before.OwnerRows.Version {
				t.Fatalf("unchanged read moved the cursor to %q", after)
			}
			calls = append(calls, time.Now())
			return before, before.OwnerRows.Version, true, nil
		}}
		ctx, cancel := context.WithTimeout(t.Context(), 2*unheldSnapshotPace+time.Millisecond)
		defer cancel()
		err := f.wait(ctx, before)
		if !errors.Is(err, context.DeadlineExceeded) || len(calls) != 3 {
			t.Fatalf("unchanged row cursor woke the owner or escaped pacing: calls=%d elapsed=%s err=%v", len(calls), time.Since(started), err)
		}
		if got := strings.Count(warnings.String(), "owner snapshot read made no progress"); got != 1 {
			t.Fatalf("warning count %d, want one", got)
		}
		for i := 1; i < len(calls); i++ {
			if gap := calls[i].Sub(calls[i-1]); gap < unheldSnapshotPace {
				t.Fatalf("requests %d and %d were only %s apart", i, i+1, gap)
			}
		}
	})
}

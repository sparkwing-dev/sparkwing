package nodehost

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/secrets"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func TestIdleFlushNeverSplitsALineWhileOutputKeepsArriving(t *testing.T) {
	command := func(logs *planningLogs, ctx context.Context, chunk string) error {
		return logs.stream(ctx, "exec:1:stdout", nodewire.FrameLog{Level: "info"}, []byte(chunk), false)
	}
	for _, test := range []struct {
		name  string
		write func(logs *planningLogs, ctx context.Context, chunk string) error
	}{
		{"host command", command},
		{"SDK process text", func(logs *planningLogs, ctx context.Context, chunk string) error {
			return logs.text(ctx, "warn", chunk, false)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var mu sync.Mutex
				var got []string
				records := func() []string {
					mu.Lock()
					defer mu.Unlock()
					return slices.Clone(got)
				}
				logs := &planningLogs{known: true, masker: secrets.NewMasker(), sink: func(_ context.Context, frame nodewire.FrameLog) error {
					mu.Lock()
					got = append(got, frame.Message)
					mu.Unlock()
					// safety: sleeping for a fragment would hold the log mutex and hang the bubble instead of failing.
					if strings.HasPrefix(frame.Message, "line-") {
						time.Sleep(25 * time.Millisecond)
					}
					return nil
				}}
				var want []string
				chunk := "li"
				for n := range 50 {
					if err := test.write(logs, t.Context(), chunk); err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
					want = append(want, fmt.Sprintf("line-%d", n))
					chunk = fmt.Sprintf("ne-%d\nli", n)
				}
				if err := test.write(logs, t.Context(), chunk); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if got := records(); !slices.Equal(got, want) {
					t.Fatalf("output that never went idle was split: got %q, want %q", got, want)
				}
				time.Sleep(25 * time.Millisecond)
				synctest.Wait()
				want = append(want, "li")
				if got := records(); !slices.Equal(got, want) {
					t.Fatalf("idle partial line was held: got %q, want %q", got, want)
				}
				if err := logs.finish(t.Context()); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

func TestHighVolumeOutputLinesStayWhole(t *testing.T) {
	const lines = 200_000
	path := filepath.Join(t.TempDir(), "output")
	want := make([]string, lines)
	for n := range want {
		want[n] = fmt.Sprintf("line-%d", n)
	}
	if err := os.WriteFile(path, []byte(strings.Join(want, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		// safety: a file read never waits, so the fake clock advances only while the sink is slow.
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		var freshRead atomic.Bool
		logs := &planningLogs{known: true, masker: secrets.NewMasker(), sink: func(_ context.Context, frame nodewire.FrameLog) error {
			got = append(got, frame.Message)
			// safety: sleeping again while a fired timer waits for the log mutex hangs the bubble.
			if freshRead.CompareAndSwap(true, false) {
				time.Sleep(25 * time.Millisecond)
			}
			return nil
		}}
		session := &protocolSession{logCtx: t.Context(), cfg: ProtocolSessionConfig{output: logs, Activity: ExecutorActivity{Progress: func() {
			synctest.Wait()
			freshRead.Store(true)
		}}}}
		session.streams.Add(1)
		go session.readProtocolText(file, "info")
		session.streams.Wait()
		if err := logs.finish(t.Context()); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) {
			at := 0
			for at < min(len(got), len(want))-1 && got[at] == want[at] {
				at++
			}
			t.Fatalf("%d records for %d lines; first difference at %d: got %q then %q, want %q", len(got), len(want), at, got[at], got[min(at+1, len(got)-1)], want[at])
		}
	})
}

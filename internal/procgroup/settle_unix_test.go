//go:build !windows

package procgroup

import (
	"bytes"
	"log"
	"log/slog"
	"maps"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestCleanupWaitsForUnknownExitsWithinTheLimit(t *testing.T) {
	const leader = 81
	identity := SessionIdentity{LeaderPID: leader, SessionID: leader, BirthToken: "birth-81"}
	const releasedAt = unknownExitLimit / 2
	exiting := Info{PID: 90, Group: 90, State: "R", Birth: "birth-90", Exiting: true}
	alsoExiting := Info{PID: 93, Group: 90, State: "R", Birth: "birth-93", Exiting: true}
	reused := Info{PID: 90, Group: 90, State: "R", Birth: "birth-later", Exiting: true}
	inLeaderGroup := Info{PID: 92, Group: leader, State: "R", Birth: "birth-92", Exiting: true}
	strangersExit := Info{PID: 95, Group: 94, State: "R", Birth: "birth-95", Exiting: true}
	stranger := Info{PID: 94, Group: 94, Session: 94, State: "S", Birth: "birth-94"}
	live := Info{PID: 91, Group: 91, Session: leader, State: "S", Birth: "birth-91"}
	readers := map[string]func(t *testing.T) bool{
		"Finish": func(t *testing.T) bool {
			empty, err := descendantsEmpty(&sessionCleanup{ids: []int{leader}}, leader, true, true)
			if err != nil {
				t.Fatal(err)
			}
			return empty
		},
		"SessionEmpty": func(t *testing.T) bool {
			empty, err := SessionEmpty(identity)
			if err != nil {
				t.Fatal(err)
			}
			return empty
		},
		"LiveSessions": func(t *testing.T) bool {
			sessions, err := LiveSessions([]int{leader})
			if err != nil {
				t.Fatal(err)
			}
			return !sessions[leader]
		},
	}
	for name, read := range readers {
		for _, tc := range []struct {
			name    string
			table   func(time.Duration) []Info
			empty   bool
			minimum time.Duration
			warn    [][]int
		}{
			{"nothing exiting", func(time.Duration) []Info { return nil }, true, 0, nil},
			{"released within the limit", func(at time.Duration) []Info {
				if at < releasedAt {
					return []Info{exiting}
				}
				return nil
			}, true, releasedAt, nil},
			{"stuck past the limit", func(time.Duration) []Info {
				return []Info{exiting, alsoExiting}
			}, true, unknownExitLimit, [][]int{{90, 93}}},
			{"known by the leader's group", func(time.Duration) []Info { return []Info{inLeaderGroup} }, false, 0, nil},
			{"known by a stranger's group", func(time.Duration) []Info { return []Info{strangersExit, stranger} }, true, 0, nil},
			{"replaced by a stranger", func(at time.Duration) []Info {
				if at == 0 {
					return []Info{exiting}
				}
				return []Info{reused}
			}, true, 0, nil},
			{"started a process before its exit", func(at time.Duration) []Info {
				if at == 0 {
					return []Info{exiting}
				}
				return []Info{live}
			}, false, 0, nil},
		} {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				original := sessionProcessTable
				originalLog := unknownExitLog
				t.Cleanup(func() {
					sessionProcessTable = original
					unknownExitLog = originalLog
				})
				synctest.Test(t, func(t *testing.T) {
					start := time.Now()
					var warned [][]int
					unknownExitLog = func(_ []int, exiting []Info) {
						if elapsed := time.Since(start); elapsed != unknownExitLimit {
							t.Errorf("warned after %s, want %s", elapsed, unknownExitLimit)
						}
						var pids []int
						for _, process := range exiting {
							pids = append(pids, process.PID)
						}
						warned = append(warned, pids)
					}
					sessionProcessTable = func(bool) ([]Info, error) { return tc.table(time.Since(start)), nil }
					empty := read(t)
					if took := time.Since(start); empty != tc.empty || took < tc.minimum || took > unknownExitLimit {
						t.Fatalf("empty = %t after %s, want %t after %s to %s", empty, took, tc.empty, tc.minimum, unknownExitLimit)
					}
					if !reflect.DeepEqual(warned, tc.warn) {
						t.Fatalf("processes warned about = %v, want %v", warned, tc.warn)
					}
				})
			})
		}
	}
}

func TestCleanupListsAgainAfterAFirstListingSlowerThanTheLimit(t *testing.T) {
	original := sessionProcessTable
	t.Cleanup(func() { sessionProcessTable = original })
	synctest.Test(t, func(t *testing.T) {
		exiting := Info{PID: 90, Group: 90, State: "R", Birth: "birth-90", Exiting: true}
		forked := Info{PID: 91, Group: 90, Session: 81, State: "S", Birth: "birth-91"}
		listed := false
		sessionProcessTable = func(bool) ([]Info, error) {
			if listed {
				return []Info{forked}, nil
			}
			listed = true
			time.Sleep(2 * unknownExitLimit)
			return []Info{exiting}, nil
		}
		sessions, err := LiveSessions([]int{81})
		if err != nil {
			t.Fatal(err)
		}
		if want := map[int]bool{81: true}; !maps.Equal(sessions, want) {
			t.Fatalf("live sessions = %v, want %v, found by a second listing", sessions, want)
		}
	})
}

func TestAStuckExitDoesNotHideALiveSession(t *testing.T) {
	original := sessionProcessTable
	t.Cleanup(func() { sessionProcessTable = original })
	synctest.Test(t, func(t *testing.T) {
		sessionProcessTable = func(bool) ([]Info, error) {
			return []Info{
				{PID: 90, Group: 90, State: "R", Birth: "birth-90", Exiting: true},
				{PID: 91, Group: 91, Session: 81, State: "S", Birth: "birth-91"},
				{PID: 92, Group: 92, Session: 82, State: "Z", Birth: "birth-92"},
			}, nil
		}
		sessions, err := LiveSessions([]int{81})
		if err != nil {
			t.Fatal(err)
		}
		if want := map[int]bool{81: true}; !maps.Equal(sessions, want) {
			t.Fatalf("live sessions = %v, want %v", sessions, want)
		}
	})
}

func TestUnknownExitWarningNamesTheSessionsAndEachProcess(t *testing.T) {
	var logged bytes.Buffer
	original := slog.Default()
	writer, flags := log.Writer(), log.Flags()
	t.Cleanup(func() {
		slog.SetDefault(original)
		log.SetOutput(writer)
		log.SetFlags(flags)
	})
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	unknownExitLog([]int{81, 82}, []Info{{PID: 90, Group: 91}, {PID: 92, Group: 93}})
	if got := logged.String(); strings.Count(got, "level=WARN") != 1 || !strings.Contains(got, `sessions="[81 82]" processes="pid 90 group 91, pid 92 group 93"`) {
		t.Fatalf("log = %q, want one warning naming both sessions and both processes", got)
	}
}

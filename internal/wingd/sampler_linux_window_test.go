//go:build linux

package wingd

import (
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sparkwing-dev/sparkwing/internal/procenv"
)

func TestUnreadableProcessCensusResetsOwnedCPU(t *testing.T) {
	const child = "limit-census-descriptors"
	if os.Args[len(os.Args)-1] != child {
		cmd := procenv.ControlCommandContext(t.Context(), nil, os.Args[0], "-test.run=^TestUnreadableProcessCensusResetsOwnedCPU$", child)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("isolated census: %v\n%s", err, output)
		}
		return
	}
	for _, stage := range []string{"first listing", "verification listing"} {
		t.Run(stage, func(t *testing.T) {
			s := newOwnedCPUSampler()
			pid := os.Getpid()
			roots := []OwnedRoot{{PID: pid, HeldSince: time.Now().Add(-time.Minute)}}
			if _, _, ok := s.sampleWithDeferred(roots, 2); !ok {
				t.Fatal("could not read the initial process table")
			}
			consumeProcessCPU(t, 80*time.Millisecond)
			var original unix.Rlimit
			if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &original); err != nil {
				t.Fatal(err)
			}
			limit := original
			limit.Cur = 0
			if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &limit); err != nil {
				t.Fatal(err)
			}
			var measured bool
			if stage == "first listing" {
				_, _, measured = s.sampleWithDeferred(roots, 2)
			} else {
				_, _, measured = s.sampleLinuxProcesses(nil, true, roots, time.Now(), time.Now, 2)
			}
			if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &original); err != nil {
				t.Fatal(err)
			}
			if measured {
				t.Fatal("accepted a failed process listing")
			}
			owned, shared, _ := s.sampleWithDeferred(roots, 2)
			if owned[pid] != 0 || shared != 0 {
				t.Fatalf("CPU crossed the missing endpoint: owned=%v shared=%v", owned, shared)
			}
			consumeProcessCPU(t, 80*time.Millisecond)
			owned, _, measured = s.sampleWithDeferred(roots, 2)
			if !measured || owned[pid] <= 0 {
				t.Fatal("new interval lost the process's CPU")
			}
		})
	}
}

func TestLinuxSampleOwned_RecordsTheListingBoundAndTheReadBoundApart(t *testing.T) {
	base := time.Now()
	readings := 0
	clock := func() time.Time {
		readings++
		return base.Add(time.Duration(readings) * time.Second)
	}

	sampler := newOwnedCPUSampler()
	if _, ok := sampler.sampleOwnedFrom(clock, []OwnedRoot{{PID: os.Getpid(), HeldSince: base}}, 8); !ok {
		t.Fatal("the scan could not list this machine's processes, so it never reached the bounds this test is about")
	}

	if readings != 2 {
		t.Fatalf("the scan read the clock %d times; want two, one bound either side of the listing", readings)
	}
	if got, want := sampler.seenSince, base.Add(time.Second); !got.Equal(want) {
		t.Errorf("the scan recorded %v as when it began listing; want the reading taken before the listing, %v: the later reading is when the listing finished, and dating against it refuses a credit the tree earned",
			got, want)
	}
	if got, want := sampler.lastAt, base.Add(2*time.Second); !got.Equal(want) {
		t.Errorf("the scan recorded %v as when it read; want the reading taken after the listing, %v: an earlier one shortens the window every first-sight credit is divided by and inflates each of them",
			got, want)
	}
}

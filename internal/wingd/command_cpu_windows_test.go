package wingd

import (
	"crypto/sha256"
	"math"
	"os"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
)

func TestWindowsCommandExitAgreesWithProcessState(t *testing.T) {
	if os.Args[len(os.Args)-1] == "cpu-worker" {
		data := make([]byte, 1<<20)
		for range 512 {
			data[0] = sha256.Sum256(data)[0]
		}
		return
	}
	sampler := newOwnedCPUSampler()
	sampler.sampleWithDeferred(nil, 2)
	start := sampler.lastAt
	child := procenv.HostCommand(os.Args[0], "-test.run=^TestWindowsCommandExitAgreesWithProcessState$", "--", "cpu-worker")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if child.ProcessState == nil {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	})
	pid := child.Process.Pid
	token, err := procgroup.ProcessBirth(pid)
	if err != nil {
		t.Fatal(err)
	}
	if err := procgroup.WaitForExit(pid); err != nil {
		t.Fatal(err)
	}
	receipt, err := readCommandExit(pid, token)
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
	want := (child.ProcessState.UserTime() + child.ProcessState.SystemTime()).Seconds()
	if want <= 0 || math.Abs(receipt.Seconds-want) > 1e-6 || receipt.Finished.Before(receipt.Birth) {
		t.Fatalf("exit counters %.7f, process state %.7f, lifetime %s", receipt.Seconds, want, receipt.Finished.Sub(receipt.Birth))
	}

	receipt.Owner, receipt.HeldSince = pid, start
	root := OwnedRoot{PID: pid, HeldSince: start, retired: true, finished: []commandExit{receipt}}
	owned, shared, measured := sampler.sampleWithDeferred([]OwnedRoot{root}, 2)
	credited := (owned[pid] + shared) * sampler.lastAt.Sub(start).Seconds()
	if !measured || math.Abs(credited-want) > 1e-6 {
		t.Fatalf("credited %.7f CPU seconds after release, want %.7f", credited, want)
	}
	owned, shared, _ = sampler.sampleWithDeferred([]OwnedRoot{root}, 2)
	if owned[pid]+shared != 0 {
		t.Fatal("credited the same exit in a later interval")
	}
}

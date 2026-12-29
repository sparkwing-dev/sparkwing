//go:build unix

package wingd

import (
	"net/http"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
)

func TestUnwatchedAdmissionKeepsCapacityWhileItsJobRuns(t *testing.T) {
	job := exec.Command("sleep", "60")
	job.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := job.Start(); err != nil {
		t.Fatal(err)
	}
	stop := func() { _ = job.Process.Kill(); _ = job.Wait() }
	t.Cleanup(stop)
	birth, err := procgroup.ProcessBirth(job.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
	d.cfg.Now = func() time.Time { return now }
	held := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "held", 2)))
	ticket := d.admissionTickets[held.ID]
	ticket.MeasurementPID, ticket.MeasurementBirth = job.Process.Pid, birth
	sweep := func() {
		t.Helper()
		if err := d.cleanupAdmissionProcesses(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := d.reapAdmission(); err != nil {
			t.Fatal(err)
		}
	}
	sweep()
	now = now.Add(time.Hour)
	sweep()
	if !ticket.Active {
		t.Fatal("a running job lost its capacity because its runner stopped watching")
	}
	stop()
	sweep()
	if ticket.Active {
		t.Fatal("the unwatched job still holds capacity after its process ended")
	}
}

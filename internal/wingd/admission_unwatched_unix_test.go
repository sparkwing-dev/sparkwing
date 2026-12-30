//go:build unix

package wingd

import (
	"net/http"
	"os/exec"
	"runtime"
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
	if !ticket.Active || ticket.Result.Cancel != nil {
		t.Fatalf("a running job was cancelled because its runner stopped watching: %+v", ticket.Result)
	}
	stop()
	sweep()
	if ticket.Active {
		t.Fatal("the unwatched job still holds capacity after its process ended")
	}
}

func TestSuspendedHostKeepsItsAdmission(t *testing.T) {
	host := exec.Command("sleep", "60")
	if err := host.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.Process.Kill(); _ = host.Wait() })
	birth, err := procgroup.ProcessBirth(host.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
	d.cfg.Now = func() time.Time { return now }
	held := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "held", 2)))
	ticket := d.admissionTickets[held.ID]
	ticket.Input.RootPID, ticket.Input.ProcessBirth = host.Process.Pid, birth
	pass := func(elapsed time.Duration) bool {
		t.Helper()
		now = now.Add(elapsed)
		if err := d.reapAdmission(); err != nil {
			t.Fatal(err)
		}
		return ticket.Active
	}
	signal := func(sig syscall.Signal, stopped bool) {
		t.Helper()
		if err := host.Process.Signal(sig); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(10 * time.Second)
		for procgroup.ProcessStopped(host.Process.Pid) != stopped {
			if time.Now().After(deadline) {
				t.Fatalf("host stopped = %t after %v", !stopped, sig)
			}
			runtime.Gosched()
		}
	}
	pass(0)
	signal(syscall.SIGSTOP, true)
	if !pass(time.Hour) {
		t.Fatal("a suspended host lost its place")
	}
	signal(syscall.SIGCONT, false)
	if !pass(admissionWatchGrace - time.Second) {
		t.Fatal("a resumed host did not get a full grace")
	}
	if pass(2 * time.Second) {
		t.Fatal("a host that resumed and never asked again keeps its capacity")
	}
}

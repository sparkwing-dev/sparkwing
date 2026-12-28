package wingd

import (
	"testing"

	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

func TestHoldsRunWhileAJobOfItCanStillBeRunning(t *testing.T) {
	job := wingwire.AdmissionRequest{RunID: wingwire.NodeHostParticipant("run-a", "build")}
	for _, tc := range []struct {
		name   string
		ticket admissionTicket
		want   bool
	}{
		{name: "active", ticket: admissionTicket{Active: true, Input: AdmissionHTTPRequest{Request: job}}, want: true},
		{name: "ended with a live process", ticket: admissionTicket{MeasurementPID: 7, Input: AdmissionHTTPRequest{Request: job}}, want: true},
		{name: "ended", ticket: admissionTicket{Input: AdmissionHTTPRequest{Request: job}}},
		{name: "owned by the run", ticket: admissionTicket{Active: true, Input: AdmissionHTTPRequest{Request: wingwire.AdmissionRequest{RunID: "child", OwnerRunID: "run-a"}}}, want: true},
		{name: "another run", ticket: admissionTicket{Active: true, Input: AdmissionHTTPRequest{Request: wingwire.AdmissionRequest{RunID: wingwire.NodeHostParticipant("run-ab", "build")}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &Daemon{admissionTickets: map[string]*admissionTicket{"ticket": &tc.ticket}}
			if got := d.holdsRun("run-a"); got != tc.want {
				t.Errorf("holds run = %t, want %t", got, tc.want)
			}
		})
	}
}

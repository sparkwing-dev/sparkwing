package wingd

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/admission"
	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

func TestSkippedBudgetEnforcementSaysWhy(t *testing.T) {
	for _, tc := range []struct {
		name   string
		birth  string
		err    error
		logged bool
	}{
		{"inspection failed", "", errors.New("permission denied"), true},
		{"process gone", "", fmt.Errorf("%w: process 7", procgroup.ErrProcessAbsent), false},
		{"pid reused", "later", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs []string
			d, err := New(Config{Home: t.TempDir(), Logf: func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }})
			if err != nil {
				t.Fatal(err)
			}
			if d.ledger, err = admission.New(admission.Config{TotalCores: 4}); err != nil {
				t.Fatal(err)
			}
			decision, _, err := d.ledger.Submit(admission.Request{ID: "run", Cores: 1})
			if err != nil {
				t.Fatal(err)
			}
			holder := &conn{role: roleHolder, leaseID: decision.Lease.ID, pid: 7}
			d.byRun = map[string]*conn{"run": holder}
			d.admissionTickets = map[string]*admissionTicket{"ticket": {
				Active: true, LeaseID: decision.Lease.ID, participant: holder,
				Input:  AdmissionHTTPRequest{RootPID: 7, ProcessBirth: "birth"},
				Result: AdmissionHTTPState{State: "granted", Grant: &wingwire.Grant{}},
			}}
			d.processBirth = func(int) (string, error) { return tc.birth, tc.err }
			d.enforceHolder = func(int, string) { t.Error("enforced a process whose identity is unknown") }
			d.enforceHolderProcess(holderEnforcement{ticketID: "ticket", lease: decision.Lease.ID, runID: "run", pid: 7, birth: "birth"})
			if got := strings.Join(logs, "\n"); (len(logs) == 1 && strings.Contains(got, "run run") && strings.Contains(got, "pid 7: permission denied")) != tc.logged || !tc.logged && len(logs) != 0 {
				t.Errorf("logged %q, want a reason = %t", logs, tc.logged)
			}
		})
	}
}

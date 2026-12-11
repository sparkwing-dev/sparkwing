//go:build darwin || linux

package wingd

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
)

func TestCPUMembershipAfterCommandExit(t *testing.T) {
	for _, confirmed := range []bool{true, false} {
		t.Run(fmt.Sprintf("confirmed_%t", confirmed), func(t *testing.T) {
			d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
			job := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "job", .25)))
			if job.State != "granted" {
				t.Fatal(job.State)
			}
			previous := d.holderSample()[0].ownership.membership.coverage
			cmd, in, _, birth := startCPUFamilyCommand(t, procenv.HostCommand("/bin/sh", "-c", "read done"))
			command := map[string]any{"pid": cmd.Process.Pid, "process_birth": birth}
			register := func() {
				admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests/"+job.ID+"/command", command))
			}
			register()
			if _, err := fmt.Fprintln(in, "done"); err != nil {
				t.Fatal(err)
			}
			if err := procgroup.WaitForExit(cmd.Process.Pid); err != nil {
				t.Fatal(err)
			}
			if confirmed {
				command["finished"] = true
				register()
			}
			if err := cmd.Wait(); err != nil {
				t.Fatal(err)
			}
			roots := d.holderSample()
			if len(roots) != 1 || len(roots[0].Members) != 0 {
				t.Fatalf("departed command retained: %+v", roots)
			}
			if got := roots[0].ownership.membership.coverage == previous && !previous.closed.Load(); got != confirmed {
				t.Fatalf("continuous coverage %v after exit, confirmed %v", got, confirmed)
			}
		})
	}
}

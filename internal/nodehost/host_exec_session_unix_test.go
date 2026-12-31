//go:build unix

package nodehost

import (
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
)

func TestCommandSessionWithoutAHomeSaysItWasNotRecorded(t *testing.T) {
	hostLog := captureHostLog(t)
	t.Setenv("SPARKWING_HOME", "")
	t.Setenv("HOME", "")
	recordCommandSession(procgroup.SessionIdentity{}, []string{"SPARKWING_RUN_ID=run", "SPARKWING_JOB_ID=job"})()
	if got := hostLog.String(); !strings.Contains(got, "SDK command session not recorded") || !strings.Contains(got, "HOME") {
		t.Errorf("host log = %q, want why the session was not recorded", got)
	}
}

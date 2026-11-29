//go:build unix && !darwin

package nodehost

import (
	"os/exec"

	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
)

func exitedHostCommandSession(*exec.Cmd) (procgroup.SessionIdentity, bool) {
	return procgroup.SessionIdentity{}, false
}

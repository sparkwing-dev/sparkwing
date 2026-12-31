package repoautomation

import (
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/pkg/projectconfig"
)

func TestRefusedBranchPatternIsNamedByPosition(t *testing.T) {
	for _, tc := range []struct{ pattern, want string }{
		{"", "branch pattern 2 is 0 bytes"},
		{strings.Repeat("b", 129), "branch pattern 2 is 129 bytes"},
	} {
		on := &projectconfig.Events{Push: &projectconfig.PushEvent{Branches: []string{"main", tc.pattern}}}
		if err := Validate(on); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("validate = %v, want %q", err, tc.want)
		}
	}
}

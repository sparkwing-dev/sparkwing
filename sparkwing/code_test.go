package sparkwing

import "testing"

func TestCodeNameFailsOutsideAJob(t *testing.T) {
	if name, err := CodeName(t.Context()); name != "" || err == nil {
		t.Fatalf("CodeName = %q, %v", name, err)
	}
}

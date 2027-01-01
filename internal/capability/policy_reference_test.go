package capability

import "testing"

func TestReferenceTargetAdmission(t *testing.T) {
	for _, tc := range []struct {
		target      PipelineReferenceTarget
		declaredAny bool
		want        bool
	}{
		{PipelineReferenceTarget{}, false, true},
		{PipelineReferenceTarget{FromAnyRun: true}, false, false},
		{PipelineReferenceTarget{FromAnyRun: true}, true, true},
	} {
		if got := tc.target.AdmittedBy(tc.declaredAny); got != tc.want {
			t.Errorf("%+v admitted by any=%v = %v, want %v", tc.target, tc.declaredAny, got, tc.want)
		}
	}
}

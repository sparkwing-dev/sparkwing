package wingd

import (
	"github.com/sparkwing-dev/sparkwing/internal/admission"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

// AdmissionPolicy is the daemon's local host-contention policy. A nil policy or
// one without a mode is auto; callers normally obtain one from ResolveAdmissionPolicy.
type AdmissionPolicy struct {
	Mode       admission.Mode
	Scheduling admission.SchedulingPolicy

	// MinCPUShare is the fraction of the machine's cores that external load cannot take off the queue's offer.
	MinCPUShare float64
}

func defaultAdmissionPolicy() AdmissionPolicy {
	return AdmissionPolicy{Mode: admission.ModeAuto, Scheduling: admission.AutoPolicy()}
}

func (c Config) admissionPolicy() AdmissionPolicy {
	if c.AdmissionPolicy == nil || c.AdmissionPolicy.Mode == "" {
		return defaultAdmissionPolicy()
	}
	return *c.AdmissionPolicy
}

func (p AdmissionPolicy) burstEnabled() bool {
	burst := p.Scheduling.Burst
	return (p.Mode == admission.ModeAuto || p.Mode == admission.ModeCustom) &&
		burst.MaxCores > 0 && burst.MaxP99 > 0
}

func (p AdmissionPolicy) measuredP99(req *wingwire.AdmissionRequest) int64 {
	if req.SampleCount < max(1, p.Scheduling.Burst.MinSamples) {
		return 0
	}
	return req.ExpectedP99MS
}

func (p AdmissionPolicy) burstEligible(req *wingwire.AdmissionRequest, resources wingwire.HostResources) bool {
	burst := p.Scheduling.Burst
	p99 := p.measuredP99(req)
	return p.burstEnabled() && p99 > 0 && p99 <= burst.MaxP99.Milliseconds() &&
		req.Resources.Cores <= burst.MaxCores && resources.Cores > 0 && resources.Cores <= burst.MaxCores
}

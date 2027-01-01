package runspec

// ProofEligible reports whether a run of r may count as a proven run at its
// commit. That lookup is not available in this version, so no run does.
func (Request) ProofEligible() bool { return false }

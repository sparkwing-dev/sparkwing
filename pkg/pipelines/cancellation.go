package pipelines

import "fmt"

// Cancellation selects which standalone invocations replace previous runs.
type Cancellation struct {
	// MaxActiveRuns limits queued and running invocations of one pipeline on the same ref.
	MaxActiveRuns *int `yaml:"max_active_runs,omitempty" json:"max_active_runs,omitempty"`
	// Eviction selects which active runs to cancel at capacity. fifo evicts in admission order.
	Eviction string `yaml:"eviction,omitempty" json:"eviction,omitempty"`
}

func (p *Cancellation) Validate() error {
	if p == nil {
		return nil
	}
	if p.MaxActiveRuns == nil && p.Eviction != "" {
		return fmt.Errorf("eviction requires max_active_runs")
	}
	if p.MaxActiveRuns != nil && (*p.MaxActiveRuns < 1 || p.Eviction != "fifo") {
		return fmt.Errorf("max_active_runs requires a positive limit and eviction: fifo")
	}
	return nil
}

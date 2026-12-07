package controllerwire

import (
	"context"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

// RunQuery selects a page of public run details. ParentRunID is an exact parent
// identity, not a prefix. Cursor is opaque and retains the same filters.
type RunQuery struct {
	ParentRunID                   string
	Limit                         int
	Cursor                        string
	Pipeline                      string
	Status                        string
	Branches                      []string
	SHA                           string
	Repos                         []string
	RootOnly                      bool
	Error                         string
	Search                        string
	StartedAfter, StartedBefore   time.Time
	FinishedAfter, FinishedBefore time.Time
	AfterNumber                   int64
	// View selects the response projection. It is independent of the selection hashed into pagination cursors.
	View string `json:"-"`
}

// MatchesFailureText reports whether selecting runs needs job or attempt details.
func (q RunQuery) MatchesFailureText() bool { return q.Error != "" || q.Search != "" }

// RunViewSummary requests identity, status, times, pipeline, repository, revision, agent and lineage.
const RunViewSummary = "summary"

type RunPage struct {
	Runs       []RunDetail `json:"runs"`
	NextCursor string      `json:"next_cursor"`
	Truncated  bool        `json:"truncated"`
	// View is RunViewSummary when every detail on the page is a summary, and empty for full details.
	View string `json:"-"`
}

// RunSummaryPage carries only the fields selected by the summary view.
type RunSummaryPage struct {
	Runs       []RunSummary `json:"runs"`
	NextCursor string       `json:"next_cursor"`
	Truncated  bool         `json:"truncated"`
	View       string       `json:"view"`
}

type RunSummary struct {
	ID                string           `json:"id"`
	Number            int64            `json:"number"`
	Team              string           `json:"team"`
	Status            string           `json:"status"`
	StateSeq          int64            `json:"state_seq"`
	StartedAt         *time.Time       `json:"started_at,omitempty"`
	FinishedAt        *time.Time       `json:"finished_at,omitempty"`
	CancelRequestedAt *time.Time       `json:"cancel_requested_at,omitempty"`
	Inputs            RunSummaryInputs `json:"inputs"`
}

type RunSummaryInputs struct {
	Pipeline string          `json:"pipeline"`
	Agent    string          `json:"agent,omitempty"`
	Git      runspec.ListGit `json:"git"`
	Lineage  runspec.Lineage `json:"lineage"`
}

// StepDetail contains display state only. Step inputs and execution credentials
// cannot enter the public observation boundary.
type StepDetail struct {
	Annotations []nodewire.Annotation `json:"annotations,omitempty"`
	JobID       string                `json:"job_id"`
	ID          string                `json:"id"`
	Label       string                `json:"label"`
	Attempt     int64                 `json:"attempt"`
	Status      string                `json:"status"`
	Outcome     string                `json:"outcome,omitempty"`
	Reason      string                `json:"reason,omitempty"`
	StartedAt   *time.Time            `json:"started_at,omitempty"`
	FinishedAt  *time.Time            `json:"finished_at,omitempty"`
	// Summary is the step's latest masked markdown summary.
	Summary string `json:"summary,omitempty"`
}

type RunSteps struct {
	Steps []StepDetail `json:"steps"`
}

// Receipt is calculated by the controller from persisted run and billing facts.
// Clients preserve its hash and settlement; they never estimate a replacement.
// Identity excludes hashes of secret arguments and uses the accepted seal hashes.
type Receipt struct {
	RunID      string          `json:"run_id"`
	Pipeline   string          `json:"pipeline"`
	GitSHA     string          `json:"git_sha"`
	Status     string          `json:"status"`
	StartedAt  *time.Time      `json:"started_at,omitempty"`
	FinishedAt *time.Time      `json:"finished_at,omitempty"`
	DurationMS int64           `json:"duration_ms"`
	Identity   ReceiptIdentity `json:"identity"`
	Steps      []ReceiptStep   `json:"steps"`
	Cost       ReceiptCost     `json:"cost"`
	ReceiptSHA string          `json:"receipt_sha"`
}

type ReceiptIdentity struct {
	PipelineVersionHash string            `json:"pipeline_version_hash"`
	InputsHash          string            `json:"inputs_hash"`
	PlanHash            string            `json:"plan_hash"`
	OutputsHash         map[string]string `json:"outputs_hash"`
}

type ReceiptStep struct {
	ID         string `json:"id"`
	JobID      string `json:"job_id"`
	DurationMS int64  `json:"duration_ms"`
	Outcome    string `json:"outcome"`
	SkipReason string `json:"skip_reason,omitempty"`
}

type ReceiptCost struct {
	Currency     string `json:"currency"`
	ComputeCents int64  `json:"compute_cents"`
	RateSource   string `json:"rate_source"`
	Settled      bool   `json:"settled"`
}

// RunReader supplies public observations through HTTP or api.sock. It shares
// ReadRun with Controller without granting engine mutation capabilities.
type RunReader interface {
	ReadRun(context.Context, string) (RunDetail, error)
	ListRuns(context.Context, RunQuery) (RunPage, error)
	LatestPipeline(context.Context, string, []string) (LatestRun, error)
	ReadSteps(context.Context, string) (RunSteps, error)
	ReadReceipt(context.Context, string) (Receipt, error)
}

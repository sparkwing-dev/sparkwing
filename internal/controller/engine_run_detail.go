package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/engine"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/routepolicy"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// RunStatusFacts combines one committed run/job snapshot with complete attempt
// history and validated log subjects from that read. Failures carry the masked
// run and job errors, including a job's reported before any attempt started and
// the run's when its pipeline failed to plan, and a generator's whose expansion
// failed. JobResults carry each job's masked summary and annotations. Notices
// carry engine version policy and unclaimed-work observations. Private fields
// stay here until the public display projection.
type RunStatusFacts struct {
	Reason                 string
	SecretPreflightRefusal string
	Snapshot               store.RunSnapshot
	Attempts               []runstate.NodeAttempt
	OwnerClaims            []runstate.OwnerClaimTime
	Logs                   []blob.LogSubject
	Failures               []store.RunFailure
	JobResults             []store.JobResult
	Notices                []engineid.Notice
	// HostIneligible explains ready jobs a local run's hosting machine cannot execute.
	HostIneligible map[string]string
}

func (s *EngineController) handleRunDetail(w http.ResponseWriter, r *http.Request, a capability.Authorized) error {
	if a.Principal.Class == capability.CredentialPeer && r.URL.Query().Get("projection") == "outcome" {
		return s.writeRunOutcome(w, r.Context(), a.Target)
	}
	detail, err := s.RunDetail(r.Context(), a)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, detail)
	return nil
}

func (s *EngineController) writeRunOutcome(w http.ResponseWriter, ctx context.Context, target capability.Target) error {
	tenant, err := s.tenantForTeam(ctx, store.Team(target.Team))
	if err != nil {
		return engineLookupError(err)
	}
	run, err := tenant.ReadRun(ctx, target.RunID)
	if err != nil {
		return engineLookupError(err)
	}
	writeJSON(w, http.StatusOK, controllerwire.RunOutcome{ID: run.ID, Status: string(run.State)})
	return nil
}

// RunDetail projects shared display inputs and public status without exposing
// execution seals. Local, remote and dashboard reads use the same projection.
func (s *EngineController) RunDetail(ctx context.Context, a capability.Authorized) (controllerwire.RunDetail, error) {
	if a.Target.Team == "" || a.Target.RunID == "" {
		return controllerwire.RunDetail{}, routepolicy.MissingEndpointPolicy()
	}
	read := s.ReadRunStatus
	if read == nil {
		if s.ResolveTenant == nil {
			return controllerwire.RunDetail{}, routepolicy.MissingEndpointPolicy()
		}
		read = s.readStoredRunStatus
	}
	facts, err := read(ctx, store.Team(a.Target.Team), a.Target.RunID)
	if err != nil {
		if errors.Is(err, store.ErrUnknownTeam) || errors.Is(err, store.ErrNoTeam) {
			return controllerwire.RunDetail{}, &apierr.Error{Code: apierr.NotFound, Message: "team is not registered"}
		}
		return controllerwire.RunDetail{}, engineLookupError(err)
	}
	detail, err := runDetailResponse(a.Target, facts)
	if err != nil {
		return controllerwire.RunDetail{}, err
	}
	// safety: the repair names team secret scopes that planning and job claims cannot read.
	if a.Access.Credential == capability.CredentialMember && facts.SecretPreflightRefusal != "" {
		detail.Notices = append(detail.Notices, engineid.Notice{Kind: engineid.NoticeSecretPreflightRefused, Reason: facts.SecretPreflightRefusal})
	}
	return detail, nil
}

func runDetailResponse(target capability.Target, facts RunStatusFacts) (controllerwire.RunDetail, error) {
	run := facts.Snapshot.Run
	if run.ID != target.RunID || string(run.Team) != target.Team || facts.Snapshot.StoreNow.IsZero() ||
		run.Request.RunID == "" || run.Request.RunID != run.ID && run.Lineage.RetryOf == "" || run.Request.Request.Team != target.Team {
		return controllerwire.RunDetail{}, errors.New("invalid persisted run status")
	}
	detail := controllerwire.RunDetail{
		Reason: facts.Reason, ID: run.ID, Number: run.Number, Team: string(run.Team), Status: string(run.State), StateSeq: run.StateSeq,
		Inputs: run.Display(), Jobs: make([]controllerwire.JobDetail, 0, len(facts.Snapshot.Nodes)),
		OwnerClaims: append([]runstate.OwnerClaimTime(nil), facts.OwnerClaims...),
		Logs:        append([]blob.LogSubject{}, facts.Logs...),
		Notices:     append([]engineid.Notice{}, facts.Notices...), StartedAt: run.StartedAt,
		FinishedAt: run.FinishedAt, CancelRequestedAt: run.CancelRequestedAt,
	}
	if reason := run.Request.Provenance.UnverifiedReason(); reason != "" {
		detail.Notices = append(detail.Notices, engineid.Notice{Kind: engineid.NoticeUnverified, Reason: reason})
	}
	if run.Spec != nil {
		if run.Spec.Request.RunID != run.Request.RunID || run.Spec.Request.Request.Team != target.Team || run.Spec.Request.Hash != run.Request.Hash {
			return controllerwire.RunDetail{}, errors.New("invalid persisted run seals")
		}
		detail.Inputs = run.Display()
		identity := run.Spec.Resolved.Engine
		detail.Engine = &identity
	}
	errorsByJob := make(map[string]string, len(facts.Failures))
	for _, failure := range facts.Failures {
		if failure.JobID == "" {
			detail.Failure = failure.Error
		} else {
			errorsByJob[failure.JobID] = failure.Error
		}
	}
	results := make(map[string]store.JobResult, len(facts.JobResults))
	for _, result := range facts.JobResults {
		results[result.JobID] = result
	}
	nodes := make(map[string]runstate.NodeRow, len(facts.Snapshot.Nodes))
	for _, row := range facts.Snapshot.Nodes {
		if row.Ref.RunID != runspec.RunID(run.ID) || row.Ref.NodeID == "" {
			return controllerwire.RunDetail{}, errors.New("invalid persisted status job")
		}
		if _, exists := nodes[string(row.Ref.NodeID)]; exists {
			return controllerwire.RunDetail{}, errors.New("duplicate persisted status job")
		}
		nodes[string(row.Ref.NodeID)] = row
		job := snapshotJob(row)
		job.Error = errorsByJob[job.ID]
		// hack: the generator itself succeeded, so without this the run fails naming a job that reads as green.
		if row.Expansion == runstate.ExpansionFailed && job.Reason == "" {
			job.Reason, job.StatusDetail = store.FailureExpansionFailed, "expansion_failed: the generated jobs were not added"
		}
		job.Summary, job.Annotations = results[job.ID].Summary, results[job.ID].Annotations
		if reason := facts.HostIneligible[job.ID]; reason != "" && job.StatusDetail == "" {
			job.StatusDetail = reason
		}
		detail.Jobs = append(detail.Jobs, job)
	}
	if err := fillJobDeclarations(detail.Jobs, nodes, facts.Snapshot); err != nil {
		return controllerwire.RunDetail{}, err
	}
	attempts, err := statusAttempts(target, nodes, facts.Attempts)
	if err != nil {
		return controllerwire.RunDetail{}, err
	}
	detail.Attempts = attempts
	knownAttempts := make(map[runspec.AttemptIdentity]bool, len(facts.Attempts))
	for _, attempt := range facts.Attempts {
		knownAttempts[attempt.Identity] = true
	}
	for _, subject := range facts.Logs {
		if subject.Team != target.Team || subject.RunID != run.ID {
			return controllerwire.RunDetail{}, errors.New("invalid persisted status log scope")
		}
		if subject.Attempt != nil {
			if !knownAttempts[*subject.Attempt] {
				return controllerwire.RunDetail{}, errors.New("invalid persisted status log attempt")
			}
		}
		if subject.Unit != nil && subject.Unit.Source != nil && nodes[subject.Unit.Source.NodeID].Ref.NodeID == "" {
			return controllerwire.RunDetail{}, errors.New("invalid persisted status log source")
		}
	}
	detail.Inputs.Lineage = run.Lineage
	if run.Retry != nil {
		detail.Retry = &controllerwire.RetryDetail{Mode: run.Retry.Mode, Reused: []string{}}
		for id := range run.Retry.Results {
			if row, ok := nodes[id]; ok && row.Status == runstate.StatusDone && row.Outcome == runstate.NodeSuccess && row.Attempt == 0 {
				detail.Retry.Reused = append(detail.Retry.Reused, id)
			}
		}
		slices.Sort(detail.Retry.Reused)
	}
	return detail, nil
}

// safety: a need on a job this run never planned would draw an edge to nothing, so only planned jobs pass.
func fillJobDeclarations(jobs []controllerwire.JobDetail, nodes map[string]runstate.NodeRow, snapshot store.RunSnapshot) error {
	continueOnError := make(map[string]bool, len(jobs))
	generatedNeeds := make(map[string][]string)
	generators := make(map[string]string)
	for i := range jobs {
		spec := nodes[jobs[i].ID].Spec
		if len(spec) == 0 {
			continue
		}
		// safety: decoded apart from the display facts, so a closure shape this projection does not expect drops only the
		// expansion diagnosis.
		var generator jobGeneratorDeclaration
		if json.Unmarshal(spec, &generator) == nil {
			for _, group := range generator.Closures.Generate {
				generators[group] = jobs[i].ID
			}
		}
		// safety: only the display facts are decoded, so a declaration this projection does not read (env values,
		// closures) can neither fail the run page nor reach it; an undecodable one shows the job without them.
		var declaration jobDisplayDeclaration
		if json.Unmarshal(spec, &declaration) != nil {
			continue
		}
		continueOnError[jobs[i].ID] = declaration.ContinueOnError
		generatedNeeds[jobs[i].ID] = declaration.NeedsGenerated
		for _, need := range append(declaration.Needs, declaration.NeedsIfPresent...) {
			if _, exists := nodes[need]; exists && !slices.Contains(jobs[i].Needs, need) {
				jobs[i].Needs = append(jobs[i].Needs, need)
			}
		}
		if _, exists := nodes[declaration.OnFailureOf]; exists {
			jobs[i].OnFailureOf = declaration.OnFailureOf
		}
		jobs[i].Groups, jobs[i].Approval = declaration.Groups, len(declaration.Approval) > 0 && string(declaration.Approval) != "null"
	}
	var dependencies map[string][]string
	resolved := false
	for i := range jobs {
		node := nodes[jobs[i].ID]
		if node.Status != runstate.StatusDone || node.FailureReason != "upstream_failed" || node.StatusDetail != "" {
			continue
		}
		if !resolved {
			// safety: display reads tolerate malformed declarations, so graph diagnostics only enrich valid topology.
			if graph, err := snapshot.Scheduling(); err == nil {
				dependencies = graph.Dependencies()
			}
			resolved = true
		}
		var blocked []string
		// safety: mirrors the scheduler, which cancels on a failed generated-group barrier before ordinary
		// dependencies, and continue_on_error on the generator does not lift that barrier.
		for _, group := range generatedNeeds[jobs[i].ID] {
			source, exists := generators[group]
			entry := fmt.Sprintf("%q (expansion failed)", source)
			if exists && nodes[source].Expansion == runstate.ExpansionFailed && !slices.Contains(blocked, entry) {
				blocked = append(blocked, entry)
			}
		}
		needs := jobs[i].Needs
		if resolved, ok := dependencies[jobs[i].ID]; ok {
			needs = resolved
		}
		for _, need := range needs {
			upstream := nodes[need]
			if need == jobs[i].OnFailureOf || continueOnError[need] {
				continue
			}
			switch upstream.Outcome {
			case runstate.NodeFailed, runstate.NodeCancelled, runstate.NodeSuperseded:
				blocked = append(blocked, fmt.Sprintf("%q (%s)", need, upstream.Outcome))
			}
		}
		if len(blocked) > 0 {
			jobs[i].StatusDetail = "upstream_failed: blocked by " + strings.Join(blocked, ", ") + "; fix the dependency and retry the run"
		}
	}
	return nil
}

type jobDisplayDeclaration struct {
	ContinueOnError bool            `json:"continue_on_error"`
	Needs           []string        `json:"deps"`
	NeedsIfPresent  []string        `json:"deps_if_present"`
	NeedsGenerated  []string        `json:"needs_generated"`
	Groups          []string        `json:"groups"`
	OnFailureOf     string          `json:"on_failure_of"`
	Approval        json.RawMessage `json:"approval"`
}

type jobGeneratorDeclaration struct {
	Closures struct {
		Generate []string `json:"generate"`
	} `json:"closures"`
}

func statusAttempts(target capability.Target, nodes map[string]runstate.NodeRow, rows []runstate.NodeAttempt) ([]controllerwire.AttemptDetail, error) {
	result := make([]controllerwire.AttemptDetail, 0, len(rows))
	type attemptKey struct {
		job     string
		attempt int64
	}
	seen := make(map[attemptKey]bool, len(rows))
	for _, row := range rows {
		id := row.Identity
		node, exists := nodes[id.NodeID]
		key := attemptKey{id.NodeID, id.Attempt}
		if !exists || id.Team != target.Team || id.RunID != target.RunID || id.Attempt <= 0 || runspec.AttemptOrdinal(id.Attempt) > node.Attempt ||
			id.Generation <= 0 || runspec.ClaimGeneration(id.Generation) > node.Generation || seen[key] {
			return nil, errors.New("invalid persisted status attempt")
		}
		seen[key] = true
		started := row.StartedAt
		result = append(result, controllerwire.AttemptDetail{
			JobID: id.NodeID, Attempt: id.Attempt, Generation: id.Generation,
			Outcome: string(row.Outcome), Reason: row.FailureReason, Executor: row.ExecutorKind,
			ExecutorName: row.ExecutorName, Location: row.ExecutorLocation,
			StartedAt: &started, FinishedAt: row.FinishedAt,
		})
	}
	return result, nil
}

func (s *EngineController) readStoredRunStatus(ctx context.Context, team store.Team, run string) (RunStatusFacts, error) {
	tenant, err := s.tenantForTeam(ctx, team)
	if err != nil {
		return RunStatusFacts{}, err
	}
	view, err := tenant.ReadRunView(ctx, run)
	if err != nil {
		return RunStatusFacts{}, err
	}
	return s.runViewStatus(ctx, view)
}

func (s *EngineController) runViewStatus(ctx context.Context, view store.RunView) (RunStatusFacts, error) {
	facts := RunStatusFacts{Reason: view.Reason, SecretPreflightRefusal: view.SecretPreflightRefusal, Snapshot: view.Snapshot, Attempts: view.Attempts, Logs: view.Logs, OwnerClaims: view.OwnerClaims, Failures: view.Failures, JobResults: view.JobResults, HostIneligible: view.HostIneligible}
	if spec := view.Snapshot.Run.Spec; spec != nil && spec.Resolved.Engine.Pin.SDK == engineid.GoSDK && spec.Resolved.Engine.Pin.Replacement != "" {
		// bug: a replacement runs the installed engine, which Resolve never holds to release policy, and a main
		// build's engine version is a pseudo-version that Evaluate refuses as an invalid release.
		facts.Notices = []engineid.Notice{engine.PinDisabledNotice(spec.Resolved.Engine.Version)}
	} else if spec != nil {
		if s.VersionPolicy == nil {
			return RunStatusFacts{}, versionPolicyUnavailable()
		}
		notices, err := s.VersionPolicy.notices(ctx, spec.Resolved.Engine.Version)
		if err != nil {
			return RunStatusFacts{}, err
		}
		facts.Notices = notices
	}
	if unclaimed := unclaimedNotice(view); unclaimed != nil {
		facts.Notices = append(facts.Notices, *unclaimed)
	}
	facts.Notices = append(facts.Notices, placementNotices(view)...)
	if view.CloudCapacitySince != nil {
		elapsed := max(time.Duration(0), view.Snapshot.StoreNow.Sub(*view.CloudCapacitySince)).Truncate(time.Second)
		facts.Notices = append(facts.Notices, engineid.Notice{Kind: engineid.NoticeCloudCapacity, Reason: fmt.Sprintf("Waiting for dedicated Cloud capacity (elapsed %s)", elapsed), Hint: "The credit hold reserves capacity. Usage billing starts when execution begins. You can cancel this run."})
	}
	return facts, nil
}

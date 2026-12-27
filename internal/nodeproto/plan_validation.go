package nodeproto

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

type planValidator struct {
	context      ValidationContext
	paths        map[string]string
	jobs         map[string]nodewire.JobSpec
	closures     map[string]string
	generators   map[string]string
	capabilities map[planCapability]bool
	concurrency  map[string]concurrencyDefinition
	newJobs      []string
	logDirs      map[string]string
}

type concurrencyDefinition struct {
	capacity int
	scope    string
	onLimit  string
}

// SecretIdentifierError reports a collision's origin and field without revealing values.
func SecretIdentifierError(path, identifier string, matcher SecretMatcher) error {
	kind := "registered secret"
	if lines, ok := matcher.(interface{ ContainsSecretLine(string) bool }); ok && lines.ContainsSecretLine(identifier) {
		kind = "line of a multi-line secret"
	}
	return sanitizePlanError(&apierr.Error{Code: hosterr.SecretInIdentifier, Message: fmt.Sprintf("%s in identifier at %s", kind, path), Details: map[string]any{"field": path}}, matcher)
}

func validatePlan(raw json.RawMessage, context ValidationContext) (nodewire.PlanDoc, error) {
	if context.Secrets == nil {
		return nodewire.PlanDoc{}, planInvalid("plan", "secret matcher is required")
	}
	plan, err := strictPlanDecode(raw, context.Secrets)
	if err != nil {
		return nodewire.PlanDoc{}, err
	}
	checkSecret := func(value, path string) error {
		return ValidateIdentifierSecret(value, path, context.Secrets)
	}
	if err := VisitPlanIdentifiers(plan, checkSecret); err != nil {
		return nodewire.PlanDoc{}, err
	}
	if err := visitConcurrencyIdentifiers(context.ExistingConcurrency, "existing_concurrency", checkSecret); err != nil {
		return nodewire.PlanDoc{}, err
	}
	for i, job := range context.ExistingJobs {
		if err := visitRegisteredJobIdentifiers(job, fmt.Sprintf("existing_jobs[%d]", i), checkSecret); err != nil {
			return nodewire.PlanDoc{}, err
		}
		if err := visitConcurrencyIdentifiers(job.Concurrency, fmt.Sprintf("existing_jobs[%d].concurrency", i), checkSecret); err != nil {
			return nodewire.PlanDoc{}, err
		}
	}
	if plan.Jobs == nil {
		return nodewire.PlanDoc{}, planInvalid("plan.jobs", "jobs array is required")
	}
	if context.Expansion {
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(raw, &fields)
		for key := range fields {
			if key != "jobs" {
				return nodewire.PlanDoc{}, planInvalid("plan."+key, "expansion may declare jobs only")
			}
		}
	}
	v := &planValidator{
		context: context, paths: map[string]string{}, jobs: map[string]nodewire.JobSpec{},
		closures: map[string]string{}, generators: map[string]string{},
		capabilities: map[planCapability]bool{},
		concurrency:  map[string]concurrencyDefinition{},
		logDirs:      map[string]string{},
	}
	for _, row := range capabilityTable() {
		if _, exists := v.capabilities[row.Feature]; exists {
			return nodewire.PlanDoc{}, planInvalid("plan", "duplicate capability row")
		}
		switch context.Placement {
		case PlacementLocal:
			v.capabilities[row.Feature] = row.Local
		case PlacementLocalTriggered:
			v.capabilities[row.Feature] = row.LocalTriggered
		case PlacementRunnerHosted:
			v.capabilities[row.Feature] = row.RunnerHosted
		case PlacementLauncher:
			v.capabilities[row.Feature] = row.Launcher
		case PlacementHere:
			v.capabilities[row.Feature] = row.Here
		case PlacementGitHubActions:
			v.capabilities[row.Feature] = row.GitHubActions
		default:
			return nodewire.PlanDoc{}, planInvalid("plan", "unknown placement")
		}
	}
	if err := v.validatePlanConcurrency(context.ExistingConcurrency, "existing_concurrency"); err != nil {
		return nodewire.PlanDoc{}, err
	}
	for i, job := range context.ExistingJobs {
		path := fmt.Sprintf("existing_jobs[%d]", i)
		if err := v.registerJob(job, path, true); err != nil {
			return nodewire.PlanDoc{}, err
		}
		if err := v.validateConcurrency(job.Concurrency, path+".concurrency", "job"); err != nil {
			return nodewire.PlanDoc{}, err
		}
	}
	for i := range plan.Jobs {
		job := &plan.Jobs[i]
		job.Requires = NormalizeLabels(job.Requires)
		job.Prefers = NormalizeLabels(job.Prefers)
	}
	for i, job := range plan.Jobs {
		if err := v.registerJob(job, fmt.Sprintf("jobs[%d]", i), context.Replay); err != nil {
			return nodewire.PlanDoc{}, err
		}
		v.newJobs = append(v.newJobs, job.ID)
	}
	if context.Expansion {
		source, ok := v.jobs[context.SourceJob]
		if !ok || context.SourceJob == "" {
			return nodewire.PlanDoc{}, planInvalid("source_job", "expansion source is absent")
		}
		if len(source.Closures.Generate) == 0 {
			return nodewire.PlanDoc{}, planInvalid("source_job", "expansion source has no generator")
		}
	}
	if err := v.validatePlanSettings(plan); err != nil {
		return nodewire.PlanDoc{}, err
	}
	for i, job := range plan.Jobs {
		if err := v.validateJob(job, fmt.Sprintf("jobs[%d]", i)); err != nil {
			return nodewire.PlanDoc{}, err
		}
	}
	if err := v.validateGraph(); err != nil {
		return nodewire.PlanDoc{}, err
	}
	return plan, nil
}

func (v *planValidator) feature(feature planCapability, path string) error {
	supported, known := v.capabilities[feature]
	if !known || !supported {
		return &apierr.Error{Code: hosterr.CapabilityUnsupported, Message: fmt.Sprintf("plan feature %s is unsupported at %s", feature, path), Details: map[string]any{"feature": feature, "placement": v.context.Placement}}
	}
	return nil
}

func (v *planValidator) identifier(value, path string) error {
	if value == "" {
		return planInvalid(path, "identifier is empty")
	}

	return nil
}

func (v *planValidator) identifiers(values []string, path string) error {
	seen := map[string]bool{}
	for i, value := range values {
		at := fmt.Sprintf("%s[%d]", path, i)
		if err := v.identifier(value, at); err != nil {
			return err
		}
		if seen[value] {
			return planInvalid(at, "duplicate identifier")
		}
		seen[value] = true
	}
	return nil
}

// safety: ext4, APFS and NTFS refuse an ASCII file name over 255 bytes, so a larger value loses job logs.
const maxLogPathComponent = 255

// LogPathComponent encodes a job ID as the ASCII directory name that holds the job's stored logs.
func LogPathComponent(jobID string) string {
	var b strings.Builder
	for i := 0; i < len(jobID); i++ {
		c := jobID[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '.' && i > 0:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "_%02x", c)
		}
	}
	return b.String()
}

// safety: hosts and stores use job IDs as slash-separated path segments, and
// every SDK's plan reaches this check, so the rule has one owner.
func jobIdentifier(id, path string) error {
	for _, seg := range strings.Split(id, "/") {
		switch {
		case seg == "":
			return planInvalid(path, fmt.Sprintf("job ID %q has an empty path segment", id))
		case seg == "." || seg == "..":
			return planInvalid(path, fmt.Sprintf("job ID %q has the path reference %q as a segment", id, seg))
		case strings.ContainsFunc(seg, func(r rune) bool { return r == '\\' || r < 0x20 || r == 0x7f }):
			return planInvalid(path, fmt.Sprintf("job ID %q contains a backslash or control character", id))
		}
	}
	return nil
}

func (v *planValidator) registerJob(job nodewire.JobSpec, path string, accepted bool) error {
	if err := v.identifier(job.ID, path+".id"); err != nil {
		return err
	}
	if err := jobIdentifier(job.ID, path+".id"); err != nil {
		return err
	}
	if _, exists := v.jobs[job.ID]; exists {
		return planInvalid(path+".id", "duplicate job ID")
	}
	component := LogPathComponent(job.ID)
	// safety: fold the encoded name; folding the ID would also refuse "É" beside "é", whose directories differ.
	logDir := strings.ToLower(component)
	// safety: a run in progress cannot rename a job it accepted, so refusing that name would only fail the run.
	if !accepted {
		if len(component) > maxLogPathComponent {
			return planInvalid(path+".id", fmt.Sprintf(`job ID %q takes %d bytes as a log directory name, over the limit of %d; shorten it (letters, digits, "-" and "." take 1 byte, every other byte takes 3)`, job.ID, len(component), maxLogPathComponent))
		}
		if other, exists := v.logDirs[logDir]; exists {
			return planInvalid(path+".id", fmt.Sprintf("job IDs %q and %q differ only by letter case, so their logs share a directory on a case-insensitive filesystem; rename one", other, job.ID))
		}
	}
	v.logDirs[logDir] = job.ID
	v.jobs[job.ID], v.paths[job.ID] = job, path
	if err := v.registerClosures(job.Closures, path+".closures", job.ID); err != nil {
		return err
	}
	for i, step := range job.Steps {
		if err := v.registerClosures(step.Closures, fmt.Sprintf("%s.steps[%d].closures", path, i), job.ID); err != nil {
			return err
		}
	}
	return nil
}

func (v *planValidator) registerClosures(c nodewire.ClosureSpec, path, jobID string) error {
	for _, entry := range []struct {
		kind string
		ids  []string
	}{
		{"skip_if", c.SkipIf},
		{"before_run", c.BeforeRun},
		{"verify", []string{c.Verify}},
		{"after_run", c.AfterRun},
		{"memo_key", []string{c.MemoKey}},
		{"generate", c.Generate},
	} {
		kind, ids := entry.kind, entry.ids
		for i, id := range ids {
			if id == "" {
				if kind == "verify" || kind == "memo_key" {
					continue
				}
				return planInvalid(fmt.Sprintf("%s.%s[%d]", path, kind, i), "identifier is empty")
			}
			at := fmt.Sprintf("%s.%s[%d]", path, kind, i)
			if err := v.identifier(id, at); err != nil {
				return err
			}
			if _, exists := v.closures[id]; exists {
				return planInvalid(at, "closure ID is not unique")
			}
			v.closures[id] = kind
			if kind == "generate" {
				v.generators[id] = jobID
			}
		}
	}
	return nil
}

func (v *planValidator) validatePlanSettings(plan nodewire.PlanDoc) error {
	if err := v.feature(capabilityJobs, "plan.jobs"); err != nil {
		return err
	}
	if len(plan.Concurrency) > 0 {
		if err := v.feature(capabilityPlanConcurrency, "plan.concurrency"); err != nil {
			return err
		}
	}
	if err := v.validatePlanConcurrency(plan.Concurrency, "plan.concurrency"); err != nil {
		return err
	}
	for _, item := range []struct {
		used bool
		name planCapability
		path string
	}{
		{plan.Priority != nil, capabilityPriority, "plan.priority"},
		{plan.ClaimWaitMS != nil, capabilityClaimWait, "plan.claim_wait_ms"},
		{plan.AdmissionClass != nil, capabilityAdmissionClass, "plan.admission_class"},
		{plan.Source != nil, capabilitySource, "plan.source"},
	} {
		if item.used {
			if err := v.feature(item.name, item.path); err != nil {
				return err
			}
		}
	}
	if plan.ClaimWaitMS != nil && *plan.ClaimWaitMS < 0 {
		return planInvalid("plan.claim_wait_ms", "duration is negative")
	}
	if plan.AdmissionClass != nil && !planOneOf(*plan.AdmissionClass, "critical", "interactive", "normal", "batch") {
		return planInvalid("plan.admission_class", "unknown admission class")
	}
	if plan.Source != nil && plan.Source.Depth != nil && *plan.Source.Depth < 0 {
		return planInvalid("plan.source.depth", "depth is negative")
	}
	return nil
}

func (v *planValidator) validatePlanConcurrency(specs []nodewire.ConcurrencySpec, path string) error {
	for i, spec := range specs {
		if spec.Scope != nil && *spec.Scope == "box" {
			return planInvalid(fmt.Sprintf("%s[%d].scope", path, i), fmt.Sprintf("run-level concurrency group %q cannot use box scope; use job-level box scope", spec.Group))
		}
	}
	return v.validateConcurrency(specs, path, "plan")
}

func (v *planValidator) validateConcurrency(specs []nodewire.ConcurrencySpec, path, level string) error {
	for i, spec := range specs {
		at := fmt.Sprintf("%s[%d]", path, i)
		if err := v.identifier(spec.Group, at+".group"); err != nil {
			return err
		}
		if spec.Capacity != nil && *spec.Capacity <= 0 || spec.Cost != nil && *spec.Cost <= 0 {
			return planInvalid(at, "explicit capacity and cost must be positive")
		}
		if spec.Scope != nil && !planOneOf(*spec.Scope, "global", "run", "box") {
			return planInvalid(at+".scope", "unknown scope")
		}
		if spec.OnLimit != nil && !planOneOf(*spec.OnLimit, "queue", "fail", "skip", "cancel_others") {
			return planInvalid(at+".on_limit", "unknown limit policy")
		}
		if spec.Scope != nil && *spec.Scope == "box" {
			if err := v.feature(capabilityBoxConcurrency, at+".scope"); err != nil {
				return err
			}
		}
		if spec.QueueTimeoutMS != nil && *spec.QueueTimeoutMS < 0 {
			return planInvalid(at, "timeout is negative")
		}
		if v.context.Expansion {
			definition := concurrencyDefinition{capacity: 1, scope: "global", onLimit: "queue"}
			if spec.Capacity != nil {
				definition.capacity = *spec.Capacity
			}
			if spec.Scope != nil {
				definition.scope = *spec.Scope
			}
			if spec.OnLimit != nil {
				definition.onLimit = *spec.OnLimit
			}
			if existing, ok := v.concurrency[level+":"+spec.Group]; ok {
				field := ""
				switch {
				case existing.capacity != definition.capacity:
					field = "capacity"
				case existing.scope != definition.scope:
					field = "scope"
				case existing.onLimit != definition.onLimit:
					field = "on_limit"
				}
				if field != "" {
					return planInvalid(at+"."+field, "concurrency group definition conflicts with another membership")
				}
			}
			v.concurrency[level+":"+spec.Group] = definition
		}
	}
	return nil
}

func planOneOf(value string, allowed ...string) bool {
	for _, candidate := range allowed {
		if value == candidate {
			return true
		}
	}
	return false
}

func sanitizePlanError(err error, secrets SecretMatcher) error {
	if err == nil || secrets == nil {
		return err
	}
	failure, ok := err.(*apierr.Error)
	if !ok {
		return err
	}
	leaks := secrets.ContainsSecret(failure.Message) || secrets.ContainsSecret(failure.Hint)
	for _, value := range failure.Details {
		if secrets.ContainsSecret(fmt.Sprint(value)) {
			leaks = true
		}
	}
	if !leaks {
		return err
	}
	for _, message := range []string{"Plan validation failed", "Rejected", "Invalid", "!"} {
		if !secrets.ContainsSecret(message) {
			return &apierr.Error{Code: failure.Code, Message: message}
		}
	}
	return &apierr.Error{Code: failure.Code}
}

func (v *planValidator) orderedJobs() []string {
	ids := make([]string, 0, len(v.jobs))
	for id := range v.jobs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

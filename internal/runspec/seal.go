package runspec

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/envredact"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// SealRequest snapshots authorized intake values without resolving their precedence.
func SealRequest(request Request, facts IntakeFacts) (SealedRequest, error) {
	for _, name := range request.SecretArgs.Value {
		_, present := request.RequestedArgs[name]
		if !present {
			return SealedRequest{}, &apierr.Error{Code: apierr.InvalidArgs, Message: "secret argument classification names an absent argument; supply the argument or omit its classification"}
		}
	}
	if request.Burst != nil {
		if err := request.Burst.Validate(); err != nil {
			return SealedRequest{}, err
		}
	}
	if request.Placement != nil {
		if request.Burst != nil {
			return SealedRequest{}, errors.New("burst and repository placement cannot both apply")
		}
		if err := request.Placement.Validate(); err != nil {
			return SealedRequest{}, err
		}
	}
	if err := ValidateAgent(request.Agent); err != nil {
		return SealedRequest{}, &apierr.Error{Code: apierr.BadRequest, Message: err.Error()}
	}
	if request.Version != 1 {
		return SealedRequest{}, errors.New("unsupported request version")
	}
	if request.Team == "" || request.Pipeline == "" || facts.RunID == "" {
		return SealedRequest{}, errors.New("request requires team, pipeline and run identity")
	}
	if request.Mode != IntakeExecute && request.Mode != IntakePublish {
		return SealedRequest{}, errors.New("invalid intake mode")
	}
	if request.Dispatch != DispatchHost && request.Dispatch != DispatchController {
		return SealedRequest{}, errors.New("invalid dispatch")
	}
	if request.LocalForeground && (request.Mode != IntakeExecute || request.Origin != OriginLocal || request.Dispatch != DispatchHost) {
		return SealedRequest{}, errors.New("foreground reservation requires local host execution")
	}
	if request.Mode == IntakeExecute && (!IsCommitID(request.Git.SHA) || !IsCommitID(request.Source.Ref)) {
		return SealedRequest{}, &apierr.Error{Code: apierr.InvalidArgs, Message: "executable intake requires resolved execution and code commits"}
	}
	if request.Mode == IntakeExecute && request.Source.WorkingTree && request.Source.Location.LocalCheckout == "" {
		return SealedRequest{}, &apierr.Error{Code: apierr.InvalidArgs, Message: "working-tree source requires a local checkout; for remote execution use sparkwing pipeline trigger --working-tree to upload a committed snapshot"}
	}
	for _, ref := range []string{request.Source.RequestedRef, request.Source.Ref, request.Source.Location.RemoteURL} {
		if err := envredact.ValidateSourceReference(ref); err != nil {
			return SealedRequest{}, err
		}
	}
	if app := request.Git.App; app.Set && app.Value.DefaultBranch != "" {
		if branch := request.Git.DefaultBranch; branch.Set && branch.Value != app.Value.DefaultBranch {
			return SealedRequest{}, errors.New("request default branch differs from App facts")
		}
		request.Git.DefaultBranch = Optional[string]{Set: true, Value: app.Value.DefaultBranch}
	}
	if err := ValidateRepoUse(request.Git.Repository.Key, RepoMachineStore); err != nil {
		return SealedRequest{}, err
	}
	sealed, err := clone(SealedRequest{Version: 1, Request: request, RunID: facts.RunID, AdmittedAt: facts.AdmittedAt.UTC(), AuthorityRef: facts.AuthorityRef, Ceilings: facts.Ceilings, Provenance: facts.Provenance, ProofEligible: request.ProofEligible()})
	if err != nil {
		return SealedRequest{}, err
	}
	sealed.Hash, err = CanonicalHash(sealed)
	return sealed, err
}

// VerifyRequest checks that a sealed request is version 1 and matches its canonical hash.
func VerifyRequest(r SealedRequest) error {
	return verifyRequest(r)
}

// VerifyRawRequest verifies both the typed sealed request and the raw JSON bytes against r.Hash,
// rejecting duplicate keys, trailing tokens, and unknown fields.
func VerifyRawRequest(raw []byte, r SealedRequest) error {
	if r.Version != 1 || r.Request.Version != 1 || r.Hash == "" {
		return errors.New("invalid request seal")
	}
	marshaled, err := json.Marshal(r)
	if err != nil {
		return errors.New("cannot encode canonical input")
	}
	rawHash, err := canonicalHashRaw(raw, true, stripRequestSealFields)
	if err != nil {
		return err
	}
	if rawHash != r.Hash {
		return drift()
	}
	// perf: when raw matches json.Marshal(r) byte-for-byte, the typed canonical hash is identical.
	if bytes.Equal(raw, marshaled) {
		return nil
	}
	typedHash, err := canonicalHashRaw(marshaled, false, stripRequestSealFields)
	if err != nil {
		return err
	}
	if typedHash != r.Hash {
		return drift()
	}
	return nil
}

func verifyRequest(r SealedRequest) error {
	if r.Version != 1 || r.Request.Version != 1 || r.Hash == "" {
		return errors.New("invalid request seal")
	}
	h, err := CanonicalHash(r)
	if err != nil {
		return err
	}
	if h != r.Hash {
		return drift()
	}
	return nil
}

// SealSpec binds the already validated plan and resolved settings to the original request.
func SealSpec(input SealInput) (Spec, error) {
	if err := verifyRequest(input.Request); err != nil {
		return Spec{}, err
	}
	request, resolved := input.Request.Request.Options, input.Resolved.Settings.Options
	sameSelection := func(want, got Setting[string]) bool {
		if want.Set {
			return want == got
		}
		return got.Value == ""
	}
	if !sameSelection(request.StartAt, resolved.StartAt) || !sameSelection(request.StopAt, resolved.StopAt) || !sameSelection(request.Only, resolved.Only) {
		return Spec{}, errors.New("resolved step window differs from sealed intake")
	}
	if !validResolvedClassification(input.Request.Request, input.Resolved) {
		return Spec{}, errors.New("resolved secret argument classification is missing or invalid")
	}
	for _, name := range input.Resolved.OptionalSecretNames {
		if !slices.Contains(input.Resolved.SecretNames, name) {
			return Spec{}, errors.New("optional secret must be declared by the pipeline")
		}
	}
	for _, name := range input.Resolved.SecretArgs {
		if _, present := input.Resolved.Args[name]; !present {
			return Spec{}, errors.New("resolved secret argument classification names an absent argument")
		}
	}
	registration, err := BuildSecretRegistration(input.Request.Request, input.Resolved)
	if err != nil {
		return Spec{}, err
	}
	if len(input.Resolved.SecretRegistration.Values) > 0 && !slices.Equal(input.Resolved.SecretRegistration.Values, registration.Values) {
		return Spec{}, drift()
	}
	input.Resolved.SecretRegistration = registration
	if branch := input.Request.Request.Git.DefaultBranch; branch.Set && input.Resolved.DefaultBranch.Set && branch.Value != input.Resolved.DefaultBranch.Value {
		return Spec{}, errors.New("resolved default branch differs from sealed intake")
	}
	if input.Resolved.DefaultBranchSource == DefaultBranchApp {
		app := input.Request.Request.Git.App
		if !app.Set || !input.Resolved.DefaultBranch.Set || input.Resolved.DefaultBranch.Value != app.Value.DefaultBranch {
			return Spec{}, errors.New("default branch does not match sealed App facts")
		}
	} else if input.Resolved.DefaultBranchSource != "" && input.Resolved.DefaultBranchSource != DefaultBranchOriginHEAD {
		return Spec{}, errors.New("invalid default branch source")
	}
	planHash, err := CanonicalHash(input.Plan)
	if err != nil {
		return Spec{}, err
	}
	spec, err := clone(Spec{Version: 1, Declarations: input.Declarations, Request: input.Request, Resolved: input.Resolved, PlanHash: planHash, SealedAt: input.Now.UTC()})
	if err != nil {
		return Spec{}, err
	}
	spec.Hash, err = CanonicalHash(spec)
	return spec, err
}

// CheckMaskingSeal refuses runs sealed before host registration became mandatory.
func CheckMaskingSeal(s Spec) error {
	if s.Resolved.SecretRegistration.Version != 1 {
		return errors.New("run was sealed without host masking registrations; start a new run instead of resuming")
	}
	return nil
}

// VerifySpec checks that a sealed spec is version 1, carries its masking seal, binds its
// request, and matches its canonical hash.
func VerifySpec(s Spec) error {
	return verifySpec(s)
}

// VerifyRawSpec verifies both the typed sealed spec and the raw JSON bytes against s.Hash,
// rejecting duplicate keys, trailing tokens, and unknown fields.
func VerifyRawSpec(raw []byte, s Spec) error {
	if err := CheckMaskingSeal(s); err != nil {
		return err
	}
	if s.Version != 1 || s.Hash == "" || s.PlanHash == "" {
		return errors.New("invalid spec seal")
	}
	if err := verifyRequest(s.Request); err != nil {
		return err
	}
	projection, err := BuildSecretRegistration(s.Request.Request, s.Resolved)
	if err != nil || !reflect.DeepEqual(projection, s.Resolved.SecretRegistration) {
		return drift()
	}
	marshaled, err := json.Marshal(s)
	if err != nil {
		return errors.New("cannot encode canonical input")
	}
	rawHash, err := canonicalHashRaw(raw, true, stripSpecSealFields)
	if err != nil {
		return err
	}
	if rawHash != s.Hash {
		return drift()
	}
	// perf: when raw matches json.Marshal(s) byte-for-byte, the typed canonical hash is identical.
	if bytes.Equal(raw, marshaled) {
		return nil
	}
	typedHash, err := canonicalHashRaw(marshaled, false, stripSpecSealFields)
	if err != nil {
		return err
	}
	if typedHash != s.Hash {
		return drift()
	}
	return nil
}

func verifySpec(s Spec) error {
	if err := CheckMaskingSeal(s); err != nil {
		return err
	}
	if s.Version != 1 || s.Hash == "" || s.PlanHash == "" {
		return errors.New("invalid spec seal")
	}
	if err := verifyRequest(s.Request); err != nil {
		return err
	}
	projection, err := BuildSecretRegistration(s.Request.Request, s.Resolved)
	if err != nil || !reflect.DeepEqual(projection, s.Resolved.SecretRegistration) {
		return drift()
	}
	h, err := CanonicalHash(s)
	if err != nil {
		return err
	}
	if h != s.Hash {
		return drift()
	}
	return nil
}

func drift() error {
	return &apierr.Error{Code: hosterr.SpecDrift, Message: "sealed run inputs differ"}
}

// CheckSeal verifies bytes as well as claimed hashes before permitting replay.
func CheckSeal(existing, proposed Spec) (bool, error) {
	if err := verifySpec(existing); err != nil {
		return false, err
	}
	if err := verifySpec(proposed); err != nil {
		return false, err
	}
	if existing.Hash != proposed.Hash {
		return false, drift()
	}
	return true, nil
}

// CarryRetry preserves the sealed code, writer and inputs, recording the retrier separately.
func CarryRetry(input RetryInput) (RetrySnapshot, error) {
	if err := verifyRequest(input.Request); err != nil {
		return RetrySnapshot{}, err
	}
	if input.SourceRunID == "" {
		return RetrySnapshot{}, errors.New("retry requires source run identity")
	}
	if input.Spec.Set {
		if err := verifySpec(input.Spec.Value); err != nil {
			return RetrySnapshot{}, err
		}
		if input.Spec.Value.Request.Hash != input.Request.Hash {
			return RetrySnapshot{}, drift()
		}
		hash, err := CanonicalHash(input.Plan)
		if err != nil {
			return RetrySnapshot{}, err
		}
		if hash != input.Spec.Value.PlanHash {
			return RetrySnapshot{}, drift()
		}
	} else if len(input.Plan) != 0 {
		return RetrySnapshot{}, errors.New("retry plan requires an accepted spec")
	}
	lineage := input.Request.Request.Lineage
	lineage.RetryOf = input.SourceRunID
	lineage.Retrier = Optional[Actor]{Set: true, Value: input.Retrier}
	lineage.RetryReason = input.Reason
	snapshot, err := clone(RetrySnapshot{Request: input.Request, Spec: input.Spec, Lineage: lineage})
	if err != nil {
		return RetrySnapshot{}, err
	}
	snapshot.Plan = append([]byte(nil), input.Plan...)
	return snapshot, nil
}

// runContext uses sealed winners and returns a detached copy for executable consumers.
func (s Spec) runContext() Context {
	r := s.Request.Request
	git := r.Git
	if s.Resolved.DefaultBranch.Set {
		git.DefaultBranch = s.Resolved.DefaultBranch
	}
	source := r.Source
	if s.Resolved.Entrypoint != "" {
		source.Entrypoint = s.Resolved.Entrypoint
	}
	context := Context{Args: s.Resolved.Args, Git: git, Actor: r.Actor, PullRequest: r.PullRequest, Source: source, Lineage: r.Lineage, DryRun: s.Resolved.Settings.Options.DryRun.Set && s.Resolved.Settings.Options.DryRun.Value}
	context.Args = maps.Clone(context.Args)
	return context
}

// GuardContext retains provenance; origin-HEAD discovery never adds App verification.
func (s Spec) GuardContext() Context { return s.runContext() }

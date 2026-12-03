package runspec

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func testRawSealFixture(t *testing.T) (SealedRequest, []byte, Spec, []byte) {
	t.Helper()
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	commit := "0123456789abcdef0123456789abcdef01234567"
	prov, err := AssertedProvenance(RunWriter("run"), "refs/heads/main", commit, "ci")
	if err != nil {
		t.Fatal(err)
	}
	req, err := SealRequest(Request{
		Version:  1,
		Team:     "a",
		Pipeline: "ci",
		Mode:     IntakeExecute,
		Dispatch: DispatchController,
		Origin:   OriginTrigger,
		Git: Git{
			Repository: Repository{Key: "gh:1"},
			SHA:        commit,
		},
		Source: Source{
			Ref:      commit,
			Location: SourceLocation{RemoteURL: "https://example.com/acme/repo.git", PipelineDir: ".sparkwing"},
		},
		RequestedArgs: map[string]string{"env": "staging"},
		SecretArgs:    Optional[[]string]{Set: true, Value: []string{}},
	}, IntakeFacts{
		RunID:      "run",
		AdmittedAt: now,
		Provenance: prov,
	})
	if err != nil {
		t.Fatal(err)
	}
	reqRaw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	planRaw := []byte(`{"jobs":[{"id":"job-a","steps":[{"id":"s1"}]}]}`)
	spec, err := SealSpec(SealInput{
		Request:      req,
		Declarations: CheckoutDeclarations{Version: 1},
		Plan:         planRaw,
		Now:          now,
		Resolved: Resolved{
			Engine: engineid.Identity{
				Version:        "v1.0.0",
				ManifestDigest: "manifest",
				Pin:            engineid.Pin{SDK: engineid.GoSDK, Version: "v1.0.0"},
			},
			Args:       map[string]string{"env": "staging"},
			SecretArgs: []string{},
			Guards:     Guards{Passed: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	specRaw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	return req, reqRaw, spec, specRaw
}

func referenceTwoPassVerifyRawRequest(raw []byte, r SealedRequest) error {
	if err := verifyRequest(r); err != nil {
		return err
	}
	h, err := canonicalHashRaw(raw, true, stripRequestSealFields)
	if err != nil {
		return err
	}
	if h != r.Hash {
		return drift()
	}
	return nil
}

func referenceTwoPassVerifyRawSpec(raw []byte, s Spec) error {
	if err := verifySpec(s); err != nil {
		return err
	}
	h, err := canonicalHashRaw(raw, true, stripSpecSealFields)
	if err != nil {
		return err
	}
	if h != s.Hash {
		return drift()
	}
	return nil
}

func TestVerifyRawRequestAndSpecEquivalence(t *testing.T) {
	req, reqRaw, spec, specRaw := testRawSealFixture(t)

	if remarsReq, err := json.Marshal(req); err != nil || !bytes.Equal(reqRaw, remarsReq) {
		t.Fatalf("expected byte-identical request marshal (err=%v)", err)
	}
	if remarsSpec, err := json.Marshal(spec); err != nil || !bytes.Equal(specRaw, remarsSpec) {
		t.Fatalf("expected byte-identical spec marshal (err=%v)", err)
	}

	var prettyReq, prettySpec bytes.Buffer
	if err := json.Indent(&prettyReq, reqRaw, "", "  "); err != nil {
		t.Fatal(err)
	}
	if err := json.Indent(&prettySpec, specRaw, "", "  "); err != nil {
		t.Fatal(err)
	}

	unknownSpecRaw := []byte(strings.Replace(string(specRaw), `{"`, `{"unknown_extra":true,"`, 1))
	forgedUnknownHash, err := canonicalHashRaw(unknownSpecRaw, true, stripSpecSealFields)
	if err != nil {
		t.Fatal(err)
	}
	forgedUnknownSpec := spec
	forgedUnknownSpec.Hash = forgedUnknownHash
	unknownSpecForgedRaw := []byte(strings.Replace(string(unknownSpecRaw), string(spec.Hash), string(forgedUnknownHash), 1))

	caseSpecRaw := []byte(strings.Replace(string(specRaw), `"version":1`, `"Version":1`, 1))
	forgedCaseHash, err := canonicalHashRaw(caseSpecRaw, true, stripSpecSealFields)
	if err != nil {
		t.Fatal(err)
	}
	forgedCaseSpec := spec
	forgedCaseSpec.Hash = forgedCaseHash
	caseSpecForgedRaw := []byte(strings.Replace(string(caseSpecRaw), string(spec.Hash), string(forgedCaseHash), 1))

	unknownReqRaw := []byte(strings.Replace(string(reqRaw), `{"`, `{"unknown_extra":true,"`, 1))
	forgedUnknownReqHash, err := canonicalHashRaw(unknownReqRaw, true, stripRequestSealFields)
	if err != nil {
		t.Fatal(err)
	}
	forgedUnknownReq := req
	forgedUnknownReq.Hash = forgedUnknownReqHash
	unknownReqForgedRaw := []byte(strings.Replace(string(unknownReqRaw), string(req.Hash), string(forgedUnknownReqHash), 1))

	mutatedReq := req
	mutatedReq.RunID = "tampered"

	mutatedSpec := spec
	mutatedSpec.Resolved.Entrypoint = "Tampered"

	legacySpec := spec
	legacySpec.Resolved.SecretRegistration.Version = 0

	driftedMaskSpec := spec
	driftedMaskSpec.Resolved.SecretRegistration.Values = []string{"unexpected"}

	reqCases := []struct {
		name    string
		raw     []byte
		doc     SealedRequest
		wantErr bool
	}{
		{name: "exact marshal fast path", raw: reqRaw, doc: req, wantErr: false},
		{name: "pretty-printed fallback path", raw: prettyReq.Bytes(), doc: req, wantErr: false},
		{name: "duplicate top-level key", raw: []byte(strings.Replace(string(reqRaw), `{"`, `{"version":1,"`, 1)), doc: req, wantErr: true},
		{name: "trailing token", raw: append(append([]byte(nil), reqRaw...), []byte(` {}`)...), doc: req, wantErr: true},
		{name: "non-object root", raw: []byte(`[]`), doc: req, wantErr: true},
		{name: "unknown field with original hash", raw: unknownReqRaw, doc: req, wantErr: true},
		{name: "unknown field with forged raw hash", raw: unknownReqForgedRaw, doc: forgedUnknownReq, wantErr: true},
		{name: "struct mutated vs raw", raw: reqRaw, doc: mutatedReq, wantErr: true},
	}
	for _, tc := range reqCases {
		t.Run("request/"+tc.name, func(t *testing.T) {
			got := VerifyRawRequest(tc.raw, tc.doc)
			ref := referenceTwoPassVerifyRawRequest(tc.raw, tc.doc)
			if (got != nil) != tc.wantErr {
				t.Fatalf("VerifyRawRequest err = %v, wantErr=%v", got, tc.wantErr)
			}
			if (got != nil) != (ref != nil) {
				t.Fatalf("VerifyRawRequest diverged from two-pass reference: got=%v ref=%v", got, ref)
			}
		})
	}

	specCases := []struct {
		name    string
		raw     []byte
		doc     Spec
		wantErr bool
	}{
		{name: "exact marshal fast path", raw: specRaw, doc: spec, wantErr: false},
		{name: "pretty-printed fallback path", raw: prettySpec.Bytes(), doc: spec, wantErr: false},
		{name: "duplicate top-level key", raw: []byte(strings.Replace(string(specRaw), `{"`, `{"version":1,"`, 1)), doc: spec, wantErr: true},
		{name: "duplicate nested key", raw: []byte(strings.Replace(string(specRaw), `"guards":{`, `"guards":{"passed":true,`, 1)), doc: spec, wantErr: true},
		{name: "trailing token", raw: append(append([]byte(nil), specRaw...), []byte(` 123`)...), doc: spec, wantErr: true},
		{name: "non-object root", raw: []byte(`null`), doc: spec, wantErr: true},
		{name: "unknown field with original hash", raw: unknownSpecRaw, doc: spec, wantErr: true},
		{name: "unknown field with forged raw hash", raw: unknownSpecForgedRaw, doc: forgedUnknownSpec, wantErr: true},
		{name: "case-insensitive key with forged raw hash", raw: caseSpecForgedRaw, doc: forgedCaseSpec, wantErr: true},
		{name: "struct mutated vs raw", raw: specRaw, doc: mutatedSpec, wantErr: true},
		{name: "legacy missing masking version", raw: specRaw, doc: legacySpec, wantErr: true},
		{name: "drifted masking registration", raw: specRaw, doc: driftedMaskSpec, wantErr: true},
	}
	for _, tc := range specCases {
		t.Run("spec/"+tc.name, func(t *testing.T) {
			got := VerifyRawSpec(tc.raw, tc.doc)
			ref := referenceTwoPassVerifyRawSpec(tc.raw, tc.doc)
			if (got != nil) != tc.wantErr {
				t.Fatalf("VerifyRawSpec err = %v, wantErr=%v", got, tc.wantErr)
			}
			if (got != nil) != (ref != nil) {
				t.Fatalf("VerifyRawSpec diverged from two-pass reference: got=%v ref=%v", got, ref)
			}
		})
	}

	planBytes, err := json.Marshal(nodewire.PlanDoc{Jobs: []nodewire.JobSpec{{ID: "job-a", Steps: []nodewire.StepSpec{{ID: "s1"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	planHash, err := CanonicalHash(json.RawMessage(planBytes))
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyRawPlan(planBytes, planHash); err != nil {
		t.Fatalf("VerifyRawPlan valid failed: %v", err)
	}
	dupPlan := []byte(strings.Replace(string(planBytes), `{"jobs":`, `{"jobs":[],"jobs":`, 1))
	if err := VerifyRawPlan(dupPlan, planHash); err == nil {
		t.Fatal("VerifyRawPlan accepted duplicate-key plan")
	}
}

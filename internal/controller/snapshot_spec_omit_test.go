package controller

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

func TestOwnerSnapshotLeavesOutOnlyTheSpecTheOwnerHolds(t *testing.T) {
	f := newHeldSnapshotFixture(t, nil)
	f.acceptJobs(t, "build")
	read := func(held string) (runstate.RunSnapshot, http.Header) {
		t.Helper()
		r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, f.url+"/api/v1/runs/run/local-host/snapshot", nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer "+f.bearer)
		if held != "" {
			r.Header.Set(localhostwire.SpecHeldHeader, held)
		}
		response, err := f.http.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var snapshot runstate.RunSnapshot
		if err := json.NewDecoder(response.Body).Decode(&snapshot); err != nil || response.StatusCode != http.StatusOK {
			t.Fatalf("HTTP %d: %v", response.StatusCode, err)
		}
		return snapshot, response.Header
	}
	full, header := read("")
	if full.Run.Spec == nil || full.Run.Spec.Hash == "" || header.Get(localhostwire.SpecOmittedHeader) != "" {
		t.Fatalf("an owner naming no spec was not sent it: %+v", header)
	}
	hash := string(full.Run.Spec.Hash)
	omitted, omittedHeader := read(hash)
	if omitted.Run.Spec != nil || omittedHeader.Get(localhostwire.SpecOmittedHeader) != hash || omittedHeader.Get("ETag") != header.Get("ETag") {
		t.Fatalf("an owner holding the spec got spec %v, omitted %q, ETag %q against %q", omitted.Run.Spec != nil, omittedHeader.Get(localhostwire.SpecOmittedHeader), omittedHeader.Get("ETag"), header.Get("ETag"))
	}
	other, otherHeader := read("another-spec")
	if other.Run.Spec == nil || otherHeader.Get(localhostwire.SpecOmittedHeader) != "" {
		t.Fatal("an owner naming another spec was not sent this one")
	}

	var omissions []string
	inner := f.http.Transport
	f.http = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		response, err := inner.RoundTrip(r)
		if err == nil {
			omissions = append(omissions, response.Header.Get(localhostwire.SpecOmittedHeader))
		}
		return response, err
	})}
	f = newHeldSnapshotClient(t, f)
	first, err := f.host.ReadSnapshot(t.Context(), "run")
	if err != nil {
		t.Fatal(err)
	}
	second, err := f.host.ReadSnapshot(t.Context(), "run")
	if err != nil {
		t.Fatal(err)
	}
	first.StoreNow = second.StoreNow
	if !reflect.DeepEqual(first, second) || localhostwire.SnapshotVersion(second) != localhostwire.SnapshotVersion(full) {
		t.Fatal("a snapshot read with its spec left out differs from one that carried it")
	}
	if want := []string{"", hash}; !reflect.DeepEqual(omissions, want) {
		t.Fatalf("the owner's reads left out %q, want %q", omissions, want)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

package main

import (
	"errors"
	"net/http"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
)

type publicationTransport func(*http.Request) (*http.Response, error)

func (f publicationTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPublishLocalProfileSetsNoWholePublicationDeadline(t *testing.T) {
	reached := errors.New("request reached the controller")
	local := client.EngineOptions{URL: "http://controller.test", HTTP: &http.Client{Transport: publicationTransport(func(r *http.Request) (*http.Response, error) {
		if deadline, bounded := r.Context().Deadline(); bounded {
			t.Errorf("one deadline, %v, covers every upload of the run", deadline)
		}
		return nil, reached
	})}}
	if err := publishLocalProfile(t.Context(), t.TempDir(), local, "history", "local-run"); !errors.Is(err, reached) {
		t.Fatalf("publish = %v", err)
	}
}

package main

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestLocalControllerOwnerCanWriteStorageSettings(t *testing.T) {
	options := productionLocalPolicyClient(t)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, options.URL+"/api/v1/operator/object-store/settings", strings.NewReader(`{"run_retention_days":7}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := options.HTTP.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("storage settings write returned %d: %s", response.StatusCode, body)
	}
}

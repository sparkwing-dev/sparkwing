package blob

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/limits"
)

type handlerTransport struct{ handler http.Handler }

func (h handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	h.handler.ServeHTTP(w, r)
	return w.Result(), nil
}

func TestFilesystemUploadRefusalReachesTheUploader(t *testing.T) {
	const body = "bytes"
	for _, test := range []struct {
		name, job, stored, want string
	}{
		{name: "longest name", job: strings.Repeat("j", 255)},
		{name: "name too long", job: strings.Repeat("j", 256), want: "signed blob PUT local: HTTP 500 (attempts=1): the object name is longer than the storage filesystem allows; shorten the job name"},
		{name: "same bytes stored", job: "case", stored: body},
		{name: "other bytes stored", job: "case", stored: "other", want: "signed blob PUT local: HTTP 400 (attempts=1): a different object already has this name; if two job names differ only by letter case, rename one"},
	} {
		t.Run(test.name, func(t *testing.T) {
			backend, err := NewFilesystem(FilesystemOptions{Directory: t.TempDir(), Endpoint: "http://local", SigningKey: bytes.Repeat([]byte{42}, 32)})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = backend.Close() })
			upload := func(body string) error {
				key := "logs/r90/teams/acme/runs/run-1/jobs/" + test.job + "/a1-g1/manifest.json"
				expires := time.Now().Add(limits.LogUploadURLTTL - time.Minute)
				url, _, err := backend.SignLogPut(t.Context(), key, int64(len(body)), digest(body), expires)
				if err != nil {
					t.Fatal(err)
				}
				response, err := Upload(t.Context(), TransferClient{Transport: handlerTransport{backend}}, SignedTransfer{URL: url, ExpiresAt: expires, Size: int64(len(body))}, strings.NewReader(body), nil)
				if err != nil {
					return err
				}
				return response.Close()
			}
			if test.stored != "" {
				if err := upload(test.stored); err != nil {
					t.Fatal(err)
				}
			}
			err = upload(body)
			got := ""
			if err != nil {
				got = err.Error()
			}
			if got != test.want {
				t.Fatalf("upload error = %q\nwant %q", got, test.want)
			}
		})
	}
}

// A storage response can echo a signed URL, so only text from the fixed refusal set may reach the uploader's error.
func TestUploadDiscardsUnknownRefusalText(t *testing.T) {
	const secret = "signature=private-token"
	transport := handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"code":"internal","message":"` + secret + `"}}`))
	})}
	_, err := Upload(t.Context(), TransferClient{Transport: transport}, SignedTransfer{URL: "http://local/object", Size: 1}, strings.NewReader("x"), nil)
	if err == nil || err.Error() != "signed blob PUT local: HTTP 500 (attempts=1)" {
		t.Fatalf("upload error = %v", err)
	}
}

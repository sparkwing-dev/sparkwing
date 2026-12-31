package egress

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

type partialDelivery struct{ *httptest.ResponseRecorder }

func (w partialDelivery) Write(p []byte) (int, error) {
	n, _ := w.ResponseRecorder.Write(p[:min(len(p), 3)])
	return n, errors.New("disconnected")
}

func TestHandleReportsDeliveredBytesWithAndWithoutAMeter(t *testing.T) {
	for _, meter := range []*Meter{nil, New(Config{})} {
		for _, tc := range []struct {
			method string
			status int
			body   string
			want   int64
		}{
			{http.MethodGet, http.StatusOK, "payload", 3},
			{http.MethodGet, http.StatusOK, "", 0},
			{http.MethodHead, http.StatusOK, "payload", 0},
			{http.MethodGet, http.StatusForbidden, "payload", 0},
			{http.MethodGet, http.StatusPartialContent, "payload", 3},
		} {
			r := httptest.NewRequest(tc.method, "/", nil)
			got := meter.Handle(partialDelivery{httptest.NewRecorder()}, r, "principal", ClassLog, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			if tc.want == 0 && len(got) != 0 || tc.want != 0 && (len(got) != 1 || got[0].Bytes != tc.want) {
				t.Fatalf("method=%s status=%d body=%q delivered=%+v, want %d bytes", tc.method, tc.status, tc.body, got, tc.want)
			}
		}
	}
}

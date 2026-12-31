package wingd

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
)

func TestARequestNamingASemaphoreIsRefusedAndHoldsNothing(t *testing.T) {
	birth, err := procgroup.ProcessBirth(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	for field, value := range map[string]string{
		"semaphores":      `[{"name":"deploy","capacity":1,"cost":1,"policy":"queue"}]`,
		"semaphores_only": `true`,
	} {
		t.Run(field, func(t *testing.T) {
			d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
			pid := strconv.Itoa(os.Getpid())
			body := `{"request_key":"old","root_pid":` + pid + `,"process_birth":"` + birth + `","request":{"run_id":"old","pid":` + pid +
				`,"cost_source":"pin","resources":{"cores":1},"` + field + `":` + value + `}}`
			request := admissionHTTPRequest(t, t.Context(), http.MethodPost, "/requests", nil)
			sent := httptest.NewRequestWithContext(request.Context(), http.MethodPost, request.URL.Path, strings.NewReader(body))
			sent.Header = request.Header
			response := httptest.NewRecorder()
			d.admissionHTTP(http.NotFoundHandler()).ServeHTTP(response, sent)

			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), field+`\"`) {
				t.Fatalf("response %d %s, want a refusal naming %q", response.Code, response.Body, field)
			}
			if qs := queueState(t, d); len(qs.Holders) != 0 || len(qs.Waiters) != 0 {
				t.Fatalf("refused request holds or waits: %+v", qs)
			}
		})
	}
}

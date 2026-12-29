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

// safety: testdata/admission-with-semaphores.json is what the last release that arbitrated semaphores here saved for
// a holder of "deploy", a waiter blocked only by "deploy", a waiter behind that one, and a waiter short of cores.
func TestStateSavedWithSemaphoresStartsAndKeepsHostLeases(t *testing.T) {
	saved, err := os.ReadFile("testdata/admission-with-semaphores.json")
	if err != nil {
		t.Fatal(err)
	}
	birth, err := procgroup.ProcessBirth(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	peer, err := controllerPeerIdentity()
	if err != nil {
		t.Fatal(err)
	}
	subject, err := LocalSubject(peer, peer)
	if err != nil {
		t.Fatal(err)
	}
	store := &admissionMemoryStore{
		data: []byte(strings.NewReplacer(
			`"BIRTH"`, strconv.Quote(birth), "4242", strconv.Itoa(os.Getpid()), "SUBJECT", subject,
		).Replace(string(saved))),
		arrivals: map[string]uint64{"holder": 2, "group-waiter": 3, "host-waiter": 4, "later-waiter": 5},
	}

	for _, start := range []string{"upgrade", "restart"} {
		d := newHTTPAdmissionTest(t, store)
		state := func(name string) AdmissionHTTPState {
			return admissionResponse(t, admissionHTTPCall(t, d, http.MethodGet, "/requests/ticket-"+name, nil))
		}
		if got := state("holder"); got.Grant == nil || got.Grant.LeaseToken != "holder-token" || got.Grant.Resources.Cores != 0.5 {
			t.Fatalf("%s: holder = %+v, want its 0.5-core lease kept", start, got)
		}
		if got := state("group-waiter"); got.Evicted == nil || !strings.Contains(got.Evicted.Reason, `"semaphores"`) || got.Grant != nil {
			t.Fatalf("%s: group-waiter = %+v, want a refusal naming \"semaphores\"", start, got)
		}
		if got := state("host-waiter"); got.Grant == nil {
			t.Fatalf("%s: host-waiter = %+v, want the cores it was waiting behind group-waiter for", start, got)
		}
		if got := state("later-waiter"); got.Queued == nil || got.Queued.Position != 1 {
			t.Fatalf("%s: later-waiter = %+v, want it queued first", start, got)
		}
		if held := queueRow(t, queueState(t, d), "cores").Held; held != 2 {
			t.Fatalf("%s: held cores = %v, want 2", start, held)
		}
	}
}

package wingd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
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
	saved = []byte(strings.NewReplacer(
		`"BIRTH"`, strconv.Quote(birth), "4242", strconv.Itoa(os.Getpid()), "SUBJECT", subject,
	).Replace(string(saved)))
	type object = map[string]any
	named := func(list any, id string) object {
		for _, entry := range list.([]any) {
			if entry := entry.(object); entry["request_id"] == id || entry["fingerprint"] == id {
				return entry
			}
		}
		t.Fatalf("saved state has no %s", id)
		return nil
	}
	for _, test := range []struct {
		name    string
		edit    func(snapshot object, tickets any)
		holder  float64
		refuses bool
	}{
		{"waiter that fits", func(object, any) {}, 0.5, true},
		{"waiter too large to fit, for a semaphore nobody holds", func(snapshot object, tickets any) {
			delete(snapshot, "semaphores")
			delete(named(snapshot["leases"], "holder"), "claims")
			named(snapshot["waiters"], "group-waiter")["milli_cores"] = 2000
			named(tickets, "group-waiter")["charge"] = object{"cores": 2}
		}, 0.5, true},
		{"holder of a semaphore alone, with a waiter above headroom", func(snapshot object, tickets any) {
			snapshot["headroom_milli_cores"] = 1000
			named(snapshot["leases"], "holder")["milli_cores"] = 0
			named(tickets, "holder")["charge"] = object{}
			snapshot["waiters"] = slices.DeleteFunc(snapshot["waiters"].([]any), func(w any) bool { return w.(object)["request_id"] == "group-waiter" })
			named(tickets, "group-waiter")["active"] = false
		}, 0, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			var stored object
			if err := json.Unmarshal(saved, &stored); err != nil {
				t.Fatal(err)
			}
			test.edit(stored["snapshot"].(object), stored["tickets"])
			data, err := json.Marshal(stored)
			if err != nil {
				t.Fatal(err)
			}
			store := &admissionMemoryStore{data: data, arrivals: map[string]uint64{"holder": 2, "group-waiter": 3, "host-waiter": 4, "later-waiter": 5}}
			for _, start := range []string{"upgrade", "restart"} {
				d := newHTTPAdmissionTest(t, store)
				state := func(name string) AdmissionHTTPState {
					return admissionResponse(t, admissionHTTPCall(t, d, http.MethodGet, "/requests/ticket-"+name, nil))
				}
				if lease := d.admissionTickets["ticket-holder"]; !lease.Active || lease.Result.Grant.LeaseToken != "holder-token" || lease.Charge.Cores != test.holder {
					t.Fatalf("%s: holder = %+v, want its %v-core lease kept", start, lease, test.holder)
				}
				if test.refuses {
					got := state("group-waiter")
					if got.State != "evicted" || got.Evicted == nil || !strings.Contains(got.Evicted.Reason, `"semaphores"`) || got.Grant != nil || got.Queued != nil {
						t.Fatalf("%s: group-waiter = %+v, want only a refusal naming \"semaphores\"", start, got)
					}
					if d.admissionTickets["ticket-group-waiter"].Active {
						t.Fatalf("%s: the refused ticket is never pruned", start)
					}
				}
				for _, waiter := range d.ledger.Snapshot().Waiters {
					if waiter.RequestID == "group-waiter" {
						t.Fatalf("%s: the refused waiter is still in the queue", start)
					}
				}
				if got := state("host-waiter"); got.Grant == nil {
					t.Fatalf("%s: host-waiter = %+v, want it granted", start, got)
				}
				if got := state("later-waiter"); got.Queued == nil || got.Queued.Position != 1 {
					t.Fatalf("%s: later-waiter = %+v, want it queued first", start, got)
				}
				if held := queueRow(t, queueState(t, d), "cores").Held; held != test.holder+1.5 {
					t.Fatalf("%s: held cores = %v, want %v", start, held, test.holder+1.5)
				}
			}
		})
	}
}

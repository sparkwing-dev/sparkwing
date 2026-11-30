package wingd

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

type observedAdmissionStore struct {
	MachineAdmissionStore
	started chan struct{}
}

func (s *observedAdmissionStore) SaveMachineAdmission(ctx context.Context, data []byte) error {
	s.started <- struct{}{}
	return s.MachineAdmissionStore.SaveMachineAdmission(ctx, data)
}

func TestLocalStatusAnswersWhileAdmissionWaitsForSQLite(t *testing.T) {
	db, err := teststore.Open(t, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	persistence := &observedAdmissionStore{MachineAdmissionStore: db, started: make(chan struct{}, 8)}
	d := newHTTPAdmissionTest(t, persistence)
	for len(persistence.started) > 0 {
		<-persistence.started
	}
	writer, err := teststore.SQL(t, db).BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback() }()

	request := admissionHTTPRequest(t, t.Context(), http.MethodPost, "/requests", admissionTestInput(t, "fixture", 1))
	response := httptest.NewRecorder()
	mutationDone := make(chan struct{})
	go func() {
		defer close(mutationDone)
		d.admissionHTTP(http.NotFoundHandler()).ServeHTTP(response, request)
	}()
	select {
	case <-persistence.started:
	case <-time.After(time.Second):
		t.Fatal("admission did not start its SQLite write")
	}

	runtime := &localRuntime{}
	session := &localRuntimeSession{daemon: d, ready: true, logins: &dashboardLogins{}}
	d.localControl = func() LocalStatus { return runtime.control(session) }
	owner, err := controllerPeerIdentity()
	if err != nil {
		t.Fatal(err)
	}
	listener := &localHTTPListener{connections: make(chan net.Conn, 1), closed: make(chan struct{})}
	client, server := net.Pipe()
	defer client.Close()
	listener.connections <- localHTTPConnection{Conn: server, peer: owner}
	ctx, cancel := context.WithCancel(t.Context())
	serving := make(chan error, 1)
	go func() {
		serving <- d.serveIdleAPI(ctx, listener, localhostwire.LocalHTTP{API: d.controllerHTTP(http.NotFoundHandler())})
	}()
	defer func() {
		_ = writer.Rollback()
		_ = client.Close()
		cancel()
		if err := <-serving; err != nil {
			t.Error(err)
		}
	}()
	if err := client.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(client, "GET %sstatus HTTP/1.1\r\nHost: localhost\r\n\r\n", controllerHTTPPath); err != nil {
		t.Error("controller status request blocked:", err)
	} else {
		reply, err := http.ReadResponse(bufio.NewReader(client), nil)
		if err != nil {
			t.Error("controller status response blocked:", err)
		} else {
			defer reply.Body.Close()
			if reply.StatusCode != http.StatusOK {
				t.Errorf("controller status returned HTTP %d", reply.StatusCode)
			}
			var status LocalStatus
			if err := json.NewDecoder(reply.Body).Decode(&status); err != nil {
				t.Error(err)
			} else if !status.Running {
				t.Error("ready controller reported stopped")
			}
		}
	}
	select {
	case <-mutationDone:
		t.Error("admission completed while another transaction held the SQLite writer")
	default:
	}
	if err := writer.Rollback(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-mutationDone:
		admissionResponse(t, response)
	case <-time.After(5 * time.Second):
		t.Fatal("admission did not finish after the SQLite writer released")
	}
}

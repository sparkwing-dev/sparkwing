package client

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func TestProfileLocalControllerReadsTheProfileRoute(t *testing.T) {
	home := shortHome(t)
	serveHTTPFixture(t, home, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != controllerPath+"profile" || r.URL.Query().Get("type") != "cpu" || r.URL.Query().Get("seconds") != "5" {
			t.Errorf("request %s %s", r.Method, r.URL)
		}
		_, _ = w.Write([]byte("profile bytes"))
	}))
	data, err := ProfileLocalController(t.Context(), home, "cpu", 5)
	if err != nil || string(data) != "profile bytes" {
		t.Fatalf("profile %q (%v)", data, err)
	}
}

func TestProfileLocalControllerReturnsTheControllerRefusal(t *testing.T) {
	home := shortHome(t)
	serveHTTPFixture(t, home, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":{"code":"conflict","message":"another profile capture is running in this controller"}}`))
	}))
	data, err := ProfileLocalController(t.Context(), home, "heap", 0)
	var failure *apierr.Error
	if !errors.As(err, &failure) || failure.Code != apierr.Conflict || data != nil {
		t.Fatalf("refusal: data=%q err=%v", data, err)
	}
}

func TestProfileDeadlineCoversTheCaptureWindow(t *testing.T) {
	for seconds, want := range map[int]time.Duration{0: 30 * time.Second, 5: 35 * time.Second, 60: 90 * time.Second} {
		if got := profileDeadline(seconds); got != want {
			t.Fatalf("profileDeadline(%d) = %s, want %s", seconds, got, want)
		}
	}
}

func TestProfileLocalControllerReportsADroppedConnection(t *testing.T) {
	home := shortHome(t)
	serveHTTPFixture(t, home, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		connection, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_ = connection.Close()
	}))
	data, err := ProfileLocalController(t.Context(), home, "heap", 0)
	if err == nil || errors.Is(err, ErrNoDaemon) || data != nil {
		t.Fatalf("dropped connection: data=%q err=%v", data, err)
	}
}

func TestProfileLocalControllerReportsAnAbsentController(t *testing.T) {
	if _, err := ProfileLocalController(t.Context(), shortHome(t), "heap", 0); !errors.Is(err, ErrNoDaemon) {
		t.Fatalf("absent controller: %v", err)
	}
}

func TestProfileLocalControllerRefusesAnOutOfRangeWindowBeforeDialing(t *testing.T) {
	for _, seconds := range []int{-1, 61, int(^uint(0) >> 1)} {
		if _, err := ProfileLocalController(t.Context(), shortHome(t), "cpu", seconds); err == nil || errors.Is(err, ErrNoDaemon) {
			t.Fatalf("seconds %d: %v", seconds, err)
		}
	}
}

package store

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"testing"
)

func TestOpenStopsWaitingForALockedDatabaseWhenItsContextEnds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	holder, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Close() }()
	held, err := holder.beginTx(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOrLog(held)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	opened := make(chan error, 1)
	go func() {
		st, err := Open(ctx, path)
		if err == nil {
			err = errors.Join(errors.New("opened a locked database"), st.Close())
		}
		opened <- err
	}()
	stacks := make([]byte, 1<<20)
	for !bytes.Contains(stacks[:runtime.Stack(stacks, true)], []byte("sqliteDefaultBusyCallback(")) {
		select {
		case err := <-opened:
			t.Fatalf("Open of a locked database returned %v before a stack showed sqliteDefaultBusyCallback, the driver's lock wait", err)
		default:
			runtime.Gosched()
		}
	}
	cancel()
	if err := <-opened; !errors.Is(err, context.Canceled) {
		t.Fatalf("Open = %v, want the context's error", err)
	}
	if !bytes.Contains(stacks[:runtime.Stack(stacks, true)], []byte("store.(*Store).beginTx(")) {
		t.Fatal("Open returned only after SQLite gave up on the lock, not when its context ended")
	}
}

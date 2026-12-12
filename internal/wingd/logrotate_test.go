package wingd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"testing/synctest"
	"time"
)

func TestActiveControllerRotatesAndBoundsAnInheritedLog(t *testing.T) {
	home := t.TempDir()
	path, err := LogPath(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	first := bytes.Repeat([]byte("a"), 3*LogCapBytes)
	for i := 0; i < 2; i++ {
		first[len(first)-1-i] = 'z'
	}
	if _, err := f.Write(first); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		d := &Daemon{cfg: Config{Home: home}}
		go d.rotateLogs(ctx)
		synctest.Wait()
		time.Sleep(time.Minute)
		synctest.Wait()
		archived, err := os.ReadFile(path + ".1")
		if err != nil || !bytes.Equal(archived, first[len(first)-2*LogCapBytes:]) {
			t.Fatalf("archive size %d, error %v", len(archived), err)
		}
		if _, err := f.WriteString("next record"); err != nil {
			t.Fatal(err)
		}
		live, err := os.ReadFile(path)
		if err != nil || string(live) != "next record" {
			t.Fatalf("active log %q: %v", live, err)
		}
	})
}

func TestRotationMakesProgressWhileRequestsAppend(t *testing.T) {
	home := t.TempDir()
	path, err := LogPath(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(3 * LogCapBytes); err != nil {
		t.Fatal(err)
	}
	started, stop := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := f.WriteString("first request\n")
		close(started)
		for err == nil {
			select {
			case <-stop:
				done <- nil
				return
			default:
				_, err = f.WriteString("request\n")
			}
		}
		done <- err
	}()
	<-started
	rotated, err := RotateLogOverCap(home)
	close(stop)
	if writeErr := <-done; writeErr != nil {
		t.Fatal(writeErr)
	}
	if err != nil || !rotated {
		t.Fatalf("rotation during writes: rotated=%t, err=%v", rotated, err)
	}
	archive, err := os.Stat(path + ".1")
	if err != nil || archive.Size() != 2*LogCapBytes {
		t.Fatalf("archive: %v, err=%v", archive, err)
	}
}

func TestControllerLogRetainsFiveRotations(t *testing.T) {
	home := t.TempDir()
	path, err := LogPath(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	for i := byte(1); i <= 6; i++ {
		if err := os.WriteFile(path, bytes.Repeat([]byte{i}, LogCapBytes+1), 0o600); err != nil {
			t.Fatal(err)
		}
		if rotated, err := RotateLogOverCap(home); err != nil || !rotated {
			t.Fatalf("rotation %d: %t, %v", i, rotated, err)
		}
	}
	for generation := 1; generation <= 5; generation++ {
		data, err := os.ReadFile(path + "." + strconv.Itoa(generation))
		if err != nil || !bytes.Equal(data, bytes.Repeat([]byte{byte(7 - generation)}, LogCapBytes+1)) {
			t.Fatalf("generation %d: %d bytes, %v", generation, len(data), err)
		}
	}
	if _, err := os.Stat(path + ".6"); !os.IsNotExist(err) {
		t.Fatalf("unexpected sixth archive: %v", err)
	}
}

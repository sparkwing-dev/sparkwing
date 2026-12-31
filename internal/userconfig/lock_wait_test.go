package userconfig

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUpdateSaysWhatItWaitsForWhileAnotherCommandHoldsTheSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), Filename)
	unlock, err := lock(path)
	if err != nil {
		t.Fatal(err)
	}
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	stderr := os.Stderr
	os.Stderr = write
	defer func() { os.Stderr = stderr }()
	written := make(chan error, 1)
	go func() {
		written <- Write(path, Debug, "test settings", DebugConfig{PauseTimeout: new("7m")})
		_ = write.Close()
	}()

	giveUp := time.AfterFunc(time.Minute, unlock)
	noticed := false
	for lines := bufio.NewScanner(read); !noticed && lines.Scan(); {
		noticed = strings.Contains(lines.Text(), "waiting for another command to finish editing "+path)
	}
	if giveUp.Stop() {
		unlock()
	}
	if err := <-written; err != nil {
		t.Errorf("Write after the holder finished = %v", err)
	}
	if !noticed {
		t.Fatal("Write waited for the locked settings without saying so")
	}
}

package wingd

import (
	"context"
	"errors"
	"io"
	"os"
	"strconv"
	"time"
)

const (
	LogCapBytes           = 1 << 20
	logArchiveGenerations = 5
	logArchiveLimit       = 2 * LogCapBytes
)

func RotateLogOverCap(home string) (bool, error) {
	path, err := LogPath(home)
	if err != nil {
		return false, err
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return false, err
	}
	if fi.Size() <= LogCapBytes {
		return false, nil
	}
	lock, err := os.OpenFile(path+".rotate.lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return false, err
	}
	defer func() { _ = lock.Close() }()
	if acquired, err := flockTry(lock); err != nil || !acquired {
		return false, err
	}
	fi, err = f.Stat()
	if err != nil || fi.Size() <= LogCapBytes {
		return false, err
	}
	// safety: An inherited append descriptor must keep pointing at the active log.
	// Bound the archive even on the first start after a long-running older daemon.
	start := max(int64(0), fi.Size()-logArchiveLimit)
	tail, err := io.ReadAll(io.NewSectionReader(f, start, fi.Size()-start))
	if err != nil {
		return false, err
	}
	for generation := logArchiveGenerations; generation > 1; generation-- {
		from := path + "." + strconv.Itoa(generation-1)
		to := path + "." + strconv.Itoa(generation)
		if err := os.Rename(from, to); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	if err := writeAtomicFile(path+".1", tail); err != nil {
		return false, err
	}
	if err := f.Truncate(0); err != nil {
		return false, err
	}
	return true, nil
}

func (d *Daemon) rotateLogs(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := RotateLogOverCap(d.cfg.Home); err != nil {
				d.cfg.logf("rotate daemon log: %v", err)
			}
		}
	}
}

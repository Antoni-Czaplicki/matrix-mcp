package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/rs/zerolog"
)

const (
	lockPollInterval  = 250 * time.Millisecond
	lockRetryInterval = 10 * time.Second
)

// errLocked means that another process holds the lock.
var errLocked = errors.New("data directory is in use by another instance")

// lockDataDir locks dir for this process. The operating system releases the lock
// when the file is closed or the process ends, however it ends, so the file
// itself stays in place: deleting it would let two processes hold "the" lock.
func lockDataDir(dir string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return lockFile(filepath.Join(dir, "matrix-mcp.lock"))
}

// waitForLock takes the data directory lock, waiting while another instance has it.
// Two instances with the same Matrix device would publish clashing one-time keys,
// so nothing in the directory may be opened before this returns true.
func (s *service) waitForLock(ctx context.Context, dir string, log zerolog.Logger) bool {
	var reported string
	for {
		lock, err := lockDataDir(dir)
		if err == nil {
			s.lock = lock
			s.set(nil, nil, "")
			if reported != "" {
				log.Info().Msg("data directory lock acquired")
			}
			return true
		}
		interval, reason := lockRetryInterval, "the data directory can't be locked, see the server log"
		if errors.Is(err, errLocked) {
			interval, reason = lockPollInterval, "waiting for another instance to stop using the data directory"
		}
		s.set(nil, nil, reason)
		if msg := err.Error(); msg != reported {
			reported = msg
			log.Warn().Err(err).Msg("waiting for the data directory lock")
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(interval):
		}
	}
}

// unlock releases the data directory. Call it last, when nothing can write there anymore.
func (s *service) unlock() {
	if s.lock != nil {
		_ = s.lock.Close()
	}
}

func lockError(path string, err error) error {
	return fmt.Errorf("lock %s: %w", path, err)
}

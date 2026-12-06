package pkg

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultLockTimeout is the maximum time to wait for a file lock before giving up.
	DefaultLockTimeout = 15 * time.Second

	// StaleLockThreshold is the age after which a lock file is considered abandoned if process is dead.
	StaleLockThreshold = 30 * time.Second
)

type procLock struct {
	ch chan struct{}
}

var (
	procLockMu     sync.Mutex
	inProcessLocks = make(map[string]*procLock)
)

func getInProcessLock(key string) *procLock {
	procLockMu.Lock()
	defer procLockMu.Unlock()
	pl, ok := inProcessLocks[key]
	if !ok {
		pl = &procLock{ch: make(chan struct{}, 1)}
		inProcessLocks[key] = pl
	}
	return pl
}

// FileLock represents an inter-process and inter-thread file lock.
type FileLock struct {
	mu       sync.Mutex
	released bool
	path     string
	file     *os.File
	fileInfo os.FileInfo
	lockKey  string
	procLock *procLock
}

// AcquireFileLock acquires an exclusive lock file at lockPath.
// If the lock is held by another process or thread, it waits up to timeout.
func AcquireFileLock(lockPath string, timeout ...time.Duration) (*FileLock, error) {
	to := DefaultLockTimeout
	if len(timeout) > 0 && timeout[0] > 0 {
		to = timeout[0]
	}

	cleanPath := filepath.Clean(lockPath)
	if err := os.MkdirAll(filepath.Dir(cleanPath), 0755); err != nil {
		return nil, fmt.Errorf("failed to create lock directory: %w", err)
	}

	// 1. In-process channel-based lock with timeout
	pl := getInProcessLock(cleanPath)
	timer := time.NewTimer(to)
	defer timer.Stop()

	start := time.Now()
	select {
	case pl.ch <- struct{}{}:
	case <-timer.C:
		return nil, fmt.Errorf("timeout (%v) waiting for in-process lock '%s'", to, cleanPath)
	}

	// 2. Inter-process filesystem lock
	remaining := to - time.Since(start)
	if remaining <= 0 {
		remaining = 50 * time.Millisecond
	}
	deadline := time.Now().Add(remaining)
	rng := rand.New(rand.NewSource(time.Now().UnixNano()))

	for {
		// Attempt atomic file creation (O_CREATE | O_EXCL)
		f, err := os.OpenFile(cleanPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if err == nil {
			return initAcquiredFileLock(cleanPath, f, pl), nil
		}

		if !os.IsExist(err) {
			select {
			case <-pl.ch:
			default:
			}
			return nil, fmt.Errorf("failed to open lock file '%s': %w", cleanPath, err)
		}

		// File exists - attempt atomic stale-lock recovery without TOCTOU race
		if isLockStale(cleanPath) {
			if recoveredLock, acquired := tryRecoverStaleLock(cleanPath, pl); acquired {
				return recoveredLock, nil
			}
		}

		if time.Now().After(deadline) {
			select {
			case <-pl.ch:
			default:
			}
			return nil, fmt.Errorf("timeout (%v) waiting for file lock '%s'", to, cleanPath)
		}

		// Jittered backoff between 10ms and 30ms
		sleepMs := 10 + rng.Intn(20)
		time.Sleep(time.Duration(sleepMs) * time.Millisecond)
	}
}

func initAcquiredFileLock(cleanPath string, f *os.File, pl *procLock) *FileLock {
	_, _ = fmt.Fprintf(f, "%d\n%d\n", os.Getpid(), time.Now().Unix())
	_ = f.Sync()
	fi, _ := f.Stat()
	return &FileLock{
		path:     cleanPath,
		file:     f,
		fileInfo: fi,
		lockKey:  cleanPath,
		procLock: pl,
	}
}

// tryRecoverStaleLock coordinates stale lock cleanup via an exclusive recovery marker file
// (.recover) so competing workers cannot unlink a newly created active lock after a race.
func tryRecoverStaleLock(cleanPath string, pl *procLock) (*FileLock, bool) {
	recoverPath := cleanPath + ".recover"
	recFile, err := os.OpenFile(recoverPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		if os.IsExist(err) {
			if fi, statErr := os.Stat(recoverPath); statErr == nil && time.Since(fi.ModTime()) > StaleLockThreshold {
				_ = os.Remove(recoverPath)
			}
		}
		return nil, false
	}
	defer func() {
		_ = recFile.Close()
		_ = os.Remove(recoverPath)
	}()

	// Re-verify staleness inside the exclusive recovery guard before removing
	if !isLockStale(cleanPath) {
		return nil, false
	}

	if err := os.Remove(cleanPath); err != nil && !os.IsNotExist(err) {
		return nil, false
	}

	f, err := os.OpenFile(cleanPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return nil, false
	}
	return initAcquiredFileLock(cleanPath, f, pl), true
}

// Release releases the lock file and in-process mutex.
func (l *FileLock) Release() error {
	if l == nil {
		return nil
	}

	l.mu.Lock()
	if l.released {
		l.mu.Unlock()
		return nil
	}
	l.released = true
	file := l.file
	fileInfo := l.fileInfo
	lockPath := l.path
	pl := l.procLock
	l.file = nil
	l.mu.Unlock()

	defer func() {
		if pl != nil {
			select {
			case <-pl.ch:
			default:
			}
		}
	}()

	var firstErr error
	sameFile := true
	if lockPath != "" && fileInfo != nil {
		if pathStat, err := os.Stat(lockPath); err == nil {
			sameFile = os.SameFile(fileInfo, pathStat)
		} else {
			sameFile = false
		}
	}

	if file != nil {
		if err := file.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}

	if lockPath != "" && sameFile {
		if err := os.Remove(lockPath); err != nil && !os.IsNotExist(err) && firstErr == nil {
			firstErr = err
		}
	}

	return firstErr
}

// WithFileLock executes fn within an acquired file lock.
func WithFileLock(lockPath string, timeout time.Duration, fn func() error) error {
	lock, err := AcquireFileLock(lockPath, timeout)
	if err != nil {
		return err
	}
	defer func() {
		_ = lock.Release()
	}()

	return fn()
}

// LockIntegrity locks the global integrity database for read/write modifications.
func LockIntegrity(baseDir string, timeout ...time.Duration) (*FileLock, error) {
	lockPath := filepath.Join(GetLocksDir(baseDir), "integrity.lock")
	return AcquireFileLock(lockPath, timeout...)
}

// LockPackage locks a package name/target during download or extraction.
func LockPackage(target, baseDir string, timeout ...time.Duration) (*FileLock, error) {
	sanitized := sanitizeLockName(target)
	lockPath := filepath.Join(GetLocksDir(baseDir), "pkg_"+sanitized+".lock")
	return AcquireFileLock(lockPath, timeout...)
}

func sanitizeLockName(name string) string {
	r := strings.NewReplacer("..", "_", "/", "_", "\\", "_", ":", "_", "@", "_", " ", "_")
	return r.Replace(name)
}

func isLockStale(path string) bool {
	fi, err := os.Stat(path)
	if err != nil {
		return false
	}

	age := time.Since(fi.ModTime())
	if age < 5*time.Second {
		// Definitely not stale if created less than 5 seconds ago
		return false
	}

	// Read lock file content to inspect PID
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false
		}
		return age > StaleLockThreshold
	}

	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return age > StaleLockThreshold
	}

	lines := strings.Split(trimmed, "\n")
	if len(lines) > 0 && lines[0] != "" {
		pid, err := strconv.Atoi(strings.TrimSpace(lines[0]))
		if err == nil && pid > 0 {
			// Check if process is still alive
			if !isProcessAlive(pid) {
				return true
			}
			// Process is alive; do not treat as stale
			return false
		}
	}

	return age > StaleLockThreshold
}

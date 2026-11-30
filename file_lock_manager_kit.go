// Package filelockmanager provides advisory file locking via flock,
// with timeout, context cancellation, and deadlock-free upgrade support.
//
// All operations are non-blocking at the syscall level and rely on
// polling with a caller-supplied clock to implement timeouts. This
// keeps the implementation portable and testable without goroutine
// leaks or signal-based interruption.
package filelockmanager

import (
	"context"
	"errors"
	"os"
	"syscall"
	"time"
)

// ErrTimeout is returned when a lock cannot be acquired before the deadline.
var ErrTimeout = errors.New("filelockmanager: timeout acquiring lock")

// Lock represents an acquired advisory lock on a file.
type Lock struct {
	file *os.File
	mode int
}

// Manager coordinates locking on a single file. It does not own the file
// descriptor; the caller is responsible for closing the underlying file.
type Manager struct {
	file  *os.File
	clock func() time.Time
}

// NewManager creates a Manager for the given file. The clock function is
// used for all timeout calculations; passing nil uses time.Now. Tests
// should pass a deterministic clock.
func NewManager(file *os.File, clock func() time.Time) *Manager {
	if clock == nil {
		clock = time.Now
	}
	return &Manager{file: file, clock: clock}
}

// TryLock attempts to acquire an exclusive or shared lock without blocking.
// It returns ErrTimeout if the lock is held by another process.
func (m *Manager) TryLock(exclusive bool) (*Lock, error) {
	mode := syscall.LOCK_SH
	if exclusive {
		mode = syscall.LOCK_EX
	}
	return m.tryLockMode(mode)
}

// Lock acquires an exclusive or shared lock, waiting until the lock is
// available, the context is cancelled, or the timeout elapses. A zero
// timeout means wait indefinitely (until context cancellation).
func (m *Manager) Lock(ctx context.Context, exclusive bool, timeout time.Duration) (*Lock, error) {
	mode := syscall.LOCK_SH
	if exclusive {
		mode = syscall.LOCK_EX
	}
	return m.lockMode(ctx, mode, timeout)
}

// Upgrade atomically converts a shared lock to an exclusive lock. If the
// upgrade cannot be performed immediately, the shared lock is released and
// re-acquired as exclusive. This avoids the classic deadlock where two
// processes both hold shared locks and wait for exclusive access.
func (m *Manager) Upgrade(ctx context.Context, lock *Lock, timeout time.Duration) (*Lock, error) {
	if lock == nil || lock.mode != syscall.LOCK_SH {
		return nil, errors.New("filelockmanager: Upgrade requires a shared lock")
	}
	// Try non-blocking upgrade first.
	newLock, err := m.tryLockMode(syscall.LOCK_EX)
	if err == nil {
		return newLock, nil
	}
	// Release shared lock to avoid deadlock, then acquire exclusive.
	if err := m.unlock(lock); err != nil {
		return nil, err
	}
	return m.lockMode(ctx, syscall.LOCK_EX, timeout)
}

// Unlock releases the lock. The underlying file is not closed.
func (m *Manager) Unlock(lock *Lock) error {
	return m.unlock(lock)
}

func (m *Manager) tryLockMode(mode int) (*Lock, error) {
	err := syscall.Flock(int(m.file.Fd()), mode|syscall.LOCK_NB)
	if err != nil {
		if err == syscall.EWOULDBLOCK || err == syscall.EAGAIN {
			return nil, ErrTimeout
		}
		return nil, err
	}
	return &Lock{file: m.file, mode: mode}, nil
}

func (m *Manager) lockMode(ctx context.Context, mode int, timeout time.Duration) (*Lock, error) {
	deadline := m.clock().Add(timeout)
	backoff := time.Millisecond
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}
		lock, err := m.tryLockMode(mode)
		if err == nil {
			return lock, nil
		}
		if err != ErrTimeout {
			return nil, err
		}
		if timeout > 0 && !m.clock().Before(deadline) {
			return nil, ErrTimeout
		}
		// Sleep in small increments so context cancellation is responsive.
		time.Sleep(backoff)
		if backoff < 50*time.Millisecond {
			backoff *= 2
		}
	}
}

func (m *Manager) unlock(lock *Lock) error {
	if lock == nil || lock.file != m.file {
		return errors.New("filelockmanager: lock does not belong to this manager")
	}
	if err := syscall.Flock(int(m.file.Fd()), syscall.LOCK_UN); err != nil {
		return err
	}
	lock.mode = 0
	return nil
}

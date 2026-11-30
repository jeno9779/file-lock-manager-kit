package filelockmanager

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// fakeClock advances only when explicitly told to, keeping tests deterministic.
type fakeClock struct {
	now time.Time
}

func (c *fakeClock) Now() time.Time { return c.now }
func (c *fakeClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

func newTestFile(t *testing.T) (*os.File, func()) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "lockfile")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	return f, func() { f.Close() }
}

func TestTryLockExclusive(t *testing.T) {
	f, cleanup := newTestFile(t)
	defer cleanup()
	m := NewManager(f, nil)
	lock, err := m.TryLock(true)
	if err != nil {
		t.Fatalf("TryLock: %v", err)
	}
	if lock == nil {
		t.Fatal("expected non-nil lock")
	}
	if err := m.Unlock(lock); err != nil {
		t.Fatalf("Unlock: %v", err)
	}
}

func TestTryLockShared(t *testing.T) {
	f, cleanup := newTestFile(t)
	defer cleanup()
	m := NewManager(f, nil)
	lock, err := m.TryLock(false)
	if err != nil {
		t.Fatalf("TryLock shared: %v", err)
	}
	if lock.mode != syscall.LOCK_SH {
		t.Fatalf("expected shared mode, got %d", lock.mode)
	}
	if err := m.Unlock(lock); err != nil {
		t.Fatalf("Unlock: %v", err)
	}
}

func TestTryLockContention(t *testing.T) {
	f1, cleanup1 := newTestFile(t)
	defer cleanup1()
	// Open a second descriptor to the same file to simulate another process.
	f2, err := os.OpenFile(f1.Name(), os.O_RDWR, 0600)
	if err != nil {
		t.Fatalf("open second: %v", err)
	}
	defer f2.Close()

	m1 := NewManager(f1, nil)
	m2 := NewManager(f2, nil)

	lock1, err := m1.TryLock(true)
	if err != nil {
		t.Fatalf("first TryLock: %v", err)
	}
	defer m1.Unlock(lock1)

	_, err = m2.TryLock(true)
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("expected ErrTimeout, got %v", err)
	}
}

func TestLockTimeout(t *testing.T) {
	f1, cleanup1 := newTestFile(t)
	defer cleanup1()
	f2, err := os.OpenFile(f1.Name(), os.O_RDWR, 0600)
	if err != nil {
		t.Fatalf("open second: %v", err)
	}
	defer f2.Close()

	clock := &fakeClock{now: time.Unix(0, 0)}
	m1 := NewManager(f1, clock.Now)
	m2 := NewManager(f2, clock.Now)

	lock1, err := m1.TryLock(true)
	if err != nil {
		t.Fatalf("first TryLock: %v", err)
	}
	defer m1.Unlock(lock1)

	// The second manager will poll; advance the fake clock past the deadline
	// from a separate goroutine so the loop exits deterministically.
	done := make(chan struct{})
	go func() {
		// Give the lock loop a moment to start, then advance time.
		time.Sleep(10 * time.Millisecond)
		clock.Advance(time.Second)
		close(done)
	}()

	_, err = m2.Lock(context.Background(), true, 500*time.Millisecond)
	<-done
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("expected ErrTimeout, got %v", err)
	}
}

func TestLockContextCancellation(t *testing.T) {
	f1, cleanup1 := newTestFile(t)
	defer cleanup1()
	f2, err := os.OpenFile(f1.Name(), os.O_RDWR, 0600)
	if err != nil {
		t.Fatalf("open second: %v", err)
	}
	defer f2.Close()

	m1 := NewManager(f1, nil)
	m2 := NewManager(f2, nil)

	lock1, err := m1.TryLock(true)
	if err != nil {
		t.Fatalf("first TryLock: %v", err)
	}
	defer m1.Unlock(lock1)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(10 * time.Millisecond)
		cancel()
	}()

	_, err = m2.Lock(ctx, true, 0)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestUpgradeImmediate(t *testing.T) {
	f, cleanup := newTestFile(t)
	defer cleanup()
	m := NewManager(f, nil)

	shared, err := m.TryLock(false)
	if err != nil {
		t.Fatalf("shared TryLock: %v", err)
	}
	exclusive, err := m.Upgrade(context.Background(), shared, time.Second)
	if err != nil {
		t.Fatalf("Upgrade: %v", err)
	}
	if exclusive.mode != syscall.LOCK_EX {
		t.Fatalf("expected exclusive mode, got %d", exclusive.mode)
	}
	if err := m.Unlock(exclusive); err != nil {
		t.Fatalf("Unlock: %v", err)
	}
}

func TestUpgradeRequiresShared(t *testing.T) {
	f, cleanup := newTestFile(t)
	defer cleanup()
	m := NewManager(f, nil)

	exclusive, err := m.TryLock(true)
	if err != nil {
		t.Fatalf("TryLock: %v", err)
	}
	defer m.Unlock(exclusive)

	_, err = m.Upgrade(context.Background(), exclusive, time.Second)
	if err == nil {
		t.Fatal("expected error upgrading exclusive lock")
	}
}

func TestUnlockWrongManager(t *testing.T) {
	f1, cleanup1 := newTestFile(t)
	defer cleanup1()
	f2, cleanup2 := newTestFile(t)
	defer cleanup2()

	m1 := NewManager(f1, nil)
	m2 := NewManager(f2, nil)

	lock, err := m1.TryLock(true)
	if err != nil {
		t.Fatalf("TryLock: %v", err)
	}
	defer m1.Unlock(lock)

	if err := m2.Unlock(lock); err == nil {
		t.Fatal("expected error unlocking with wrong manager")
	}
}

func TestUnlockNil(t *testing.T) {
	f, cleanup := newTestFile(t)
	defer cleanup()
	m := NewManager(f, nil)
	if err := m.Unlock(nil); err == nil {
		t.Fatal("expected error unlocking nil lock")
	}
}

# file-lock-manager-kit

A small Go library for advisory file locking with `flock`, supporting timeouts, context cancellation, and deadlock-free lock upgrades.

## Usage

```go
package main

import (
	"context"
	"fmt"
	"os"
	"time"

	filelockmanager "github.com/example/file-lock-manager-kit"
)

func main() {
	f, err := os.OpenFile("data.lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		panic(err)
	}
	defer f.Close()

	m := filelockmanager.NewManager(f, nil)

	lock, err := m.Lock(context.Background(), true, 5*time.Second)
	if err != nil {
		panic(err)
	}
	defer m.Unlock(lock)

	// Upgrade from shared to exclusive without deadlocking.
	shared, err := m.TryLock(false)
	if err != nil {
		panic(err)
	}
	exclusive, err := m.Upgrade(context.Background(), shared, time.Second)
	if err != nil {
		panic(err)
	}
	defer m.Unlock(exclusive)

	fmt.Println("locked")
}
```

## Why this exists

Advisory file locks are easy to use incorrectly. The two common failure modes are:

1. Blocking forever when another process holds the lock.
2. Deadlocking when two processes hold shared locks and both try to upgrade to exclusive.

This library addresses both. `Lock` polls with a backoff and respects a deadline and a context, so callers can bound their wait. `Upgrade` releases the shared lock before attempting the exclusive acquisition, which breaks the circular wait that causes the deadlock. The trade-off is that `Upgrade` is not atomic: another process can acquire the lock between the release and the exclusive acquisition. That is the price of avoiding deadlock without a central coordinator.

## Edge cases

- `Lock` with a zero timeout waits indefinitely, but still returns promptly when the context is cancelled.
- `Upgrade` requires a shared lock; passing an exclusive lock returns an error.
- `Unlock` must be called on the same `Manager` that created the lock; otherwise it returns an error.
- The library uses `syscall.Flock`, so it is not portable to Windows. On Unix-like systems, locks are per open file description, so a single process opening the same file twice can deadlock against itself if it is not careful.

## API

- `NewManager(file *os.File, clock func() time.Time) *Manager`
- `(*Manager).TryLock(exclusive bool) (*Lock, error)`
- `(*Manager).Lock(ctx context.Context, exclusive bool, timeout time.Duration) (*Lock, error)`
- `(*Manager).Upgrade(ctx context.Context, lock *Lock, timeout time.Duration) (*Lock, error)`
- `(*Manager).Unlock(lock *Lock) error`
- `ErrTimeout`

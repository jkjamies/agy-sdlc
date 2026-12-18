package lock

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOneHolderAtATime(t *testing.T) {
	dir := t.TempDir()
	release, err := Acquire(dir, "task-KW-1")
	if err != nil {
		t.Fatal(err)
	}
	// Names are case-insensitive, like the macOS file system.
	if _, err := Acquire(dir, "task-kw-1"); !errors.Is(err, ErrBusy) {
		t.Fatalf("second Acquire: %v, want ErrBusy", err)
	}
	if other, err := Acquire(dir, "task-kw-2"); err != nil {
		t.Fatalf("a different lock must be free: %v", err)
	} else {
		other()
	}
	release()
	again, err := Acquire(dir, "task-kw-1")
	if err != nil {
		t.Fatalf("after release: %v", err)
	}
	again()
}

func TestRejectsUnsafeNames(t *testing.T) {
	for _, name := range []string{"", "../x", "a/b", ".hidden"} {
		if _, err := Acquire(t.TempDir(), name); err == nil {
			t.Errorf("Acquire(%q) succeeded", name)
		}
		if _, err := AcquireWait(t.Context(), t.TempDir(), name); err == nil {
			t.Errorf("AcquireWait(%q) succeeded", name)
		}
		if _, _, err := AcquireSlot(t.TempDir(), name, 3); err == nil {
			t.Errorf("AcquireSlot(%q) succeeded", name)
		}
	}
	if _, _, err := AcquireSlot(t.TempDir(), "agent", 0); err == nil {
		t.Error("AcquireSlot with maxSlots 0 succeeded")
	}
}

func TestAcquireWaitWaitsForHolderAndHonorsCancellation(t *testing.T) {
	dir := t.TempDir()
	first, err := Acquire(dir, "copy-repo")
	if err != nil {
		t.Fatal(err)
	}

	acquired := make(chan func(), 1)
	errs := make(chan error, 1)
	go func() {
		rel, err := AcquireWait(t.Context(), dir, "copy-repo")
		if err != nil {
			errs <- err
			return
		}
		acquired <- rel
	}()

	select {
	case <-acquired:
		t.Fatal("AcquireWait succeeded while lock was still held")
	case err := <-errs:
		t.Fatalf("AcquireWait failed early: %v", err)
	case <-time.After(80 * time.Millisecond):
	}

	first()
	var second func()
	select {
	case second = <-acquired:
	case err := <-errs:
		t.Fatalf("AcquireWait after release: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("AcquireWait did not acquire released lock")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 80*time.Millisecond)
	defer cancel()
	_, err = AcquireWait(ctx, dir, "copy-repo")
	if !errors.Is(err, ErrBusy) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancelled AcquireWait = %v, want ErrBusy and DeadlineExceeded", err)
	}
	second()
}

func TestAcquireSlotClaimsFirstFreeAndCapsAtMaxSlots(t *testing.T) {
	dir := t.TempDir()
	s1, r1, err := AcquireSlot(dir, "Agent", 3)
	if err != nil || s1 != 1 {
		t.Fatalf("first slot = %d, %v; want 1", s1, err)
	}
	defer r1()
	s2, r2, err := AcquireSlot(dir, "agent", 3)
	if err != nil || s2 != 2 {
		t.Fatalf("second slot = %d, %v; want 2", s2, err)
	}
	s3, r3, err := AcquireSlot(dir, "agent", 3)
	if err != nil || s3 != 3 {
		t.Fatalf("third slot = %d, %v; want 3", s3, err)
	}
	defer r3()
	if _, _, err := AcquireSlot(dir, "agent", 3); !errors.Is(err, ErrBusy) {
		t.Fatalf("fourth slot = %v, want ErrBusy", err)
	}
	r2()
	reclaimed, r2Again, err := AcquireSlot(dir, "agent", 3)
	if err != nil || reclaimed != 2 {
		t.Fatalf("reclaimed slot = %d, %v; want 2", reclaimed, err)
	}
	r2Again()

	notDir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := AcquireSlot(notDir, "agent", 2); err == nil || errors.Is(err, ErrBusy) {
		t.Fatalf("AcquireSlot on non-directory = %v, want filesystem error", err)
	}
}

func TestAcquireDevice(t *testing.T) {
	dir := t.TempDir()
	if DeviceLockName("ios", "iPhone 16 Pro") != DeviceLockName(" IOS ", "iphone 16 pro") {
		t.Fatal("DeviceLockName should normalize case and whitespace")
	}
	if DeviceLockName("", "") == DeviceLockName("ios", "iPhone 16 Pro") {
		t.Fatal("different devices should get distinct lock names")
	}
	rel1, err := AcquireDevice(t.Context(), dir, "ios", "iPhone 16 Pro")
	if err != nil {
		t.Fatalf("AcquireDevice(1) = %v", err)
	}
	defer rel1()

	// Different device is not blocked.
	relOther, err := AcquireDevice(t.Context(), dir, "android", "Pixel_8")
	if err != nil {
		t.Fatalf("AcquireDevice(other) = %v", err)
	}
	relOther()

	// Same device blocks until canceled.
	ctx, cancel := context.WithTimeout(t.Context(), 80*time.Millisecond)
	defer cancel()
	if _, err := AcquireDevice(ctx, dir, "ios", "iPhone 16 Pro"); !errors.Is(err, ErrBusy) {
		t.Fatalf("second AcquireDevice = %v, want ErrBusy", err)
	}
}

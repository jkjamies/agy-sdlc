package lock

import (
	"errors"
	"testing"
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
	}
}

package repoconfig

import (
	"strings"
	"testing"
)

func TestBudgetMaxVerifies(t *testing.T) {
	if got := (Budget{}).Verifies(); got != DefaultMaxVerifies {
		t.Fatalf("Budget{}.Verifies() = %d, want %d", got, DefaultMaxVerifies)
	}
	zero := 0
	if b := (Budget{MaxVerifies: &zero}); b.Verifies() != 0 || b.Validate() != nil {
		t.Fatalf("Budget{MaxVerifies: 0} = %d, err=%v", b.Verifies(), b.Validate())
	}
	three := 3
	if b := (Budget{MaxVerifies: &three}); b.Verifies() != 3 || b.Validate() != nil {
		t.Fatalf("Budget{MaxVerifies: 3} = %d, err=%v", b.Verifies(), b.Validate())
	}
	for _, bad := range []int{-1, 4} {
		v := bad
		err := (Budget{MaxVerifies: &v}).Validate()
		if err == nil || !strings.Contains(err.Error(), "max_verifies") {
			t.Fatalf("Budget{MaxVerifies: %d}.Validate() = %v, want max_verifies error", bad, err)
		}
	}
}

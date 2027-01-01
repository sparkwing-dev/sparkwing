package blob

import (
	"errors"
	"fmt"
	"testing"
)

func TestCacheMissPreservesJoinedRefusals(t *testing.T) {
	refusal := errors.New("claim fence refused")
	for _, absent := range []error{ErrNotFound, ErrIntegrity, ErrBudget} {
		if !IsCacheMiss(fmt.Errorf("cache read: %w", absent)) {
			t.Fatalf("miss rejected: %v", absent)
		}
		for _, err := range []error{errors.Join(absent, refusal), errors.Join(absent, ErrDigestNotReadable), fmt.Errorf("cache read: %w", errors.Join(absent, refusal))} {
			if IsCacheMiss(err) {
				t.Fatalf("refusal became a miss: %v", err)
			}
		}
	}
	if IsCacheMiss(nil) {
		t.Fatal("nil became a miss")
	}
}

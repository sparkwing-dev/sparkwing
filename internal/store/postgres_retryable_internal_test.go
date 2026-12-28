package store

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestPostgresRetryableReadsOnlyTheTransactionCodes(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"serialization failure":       {&pgconn.PgError{Code: "40001"}, true},
		"deadlock":                    {&pgconn.PgError{Code: "40P01"}, true},
		"lock not available":          {&pgconn.PgError{Code: "55P03"}, true},
		"wrapped":                     {fmt.Errorf("launch: %w", &pgconn.PgError{Code: "40001"}), true},
		"joined":                      {errors.Join(errors.New("rollback"), &pgconn.PgError{Code: "40P01"}), true},
		"committed then not notified": {&runCancellationNotificationError{&pgconn.PgError{Code: "40001"}}, true},
		"first of two codes decides":  {errors.Join(&pgconn.PgError{Code: "23505"}, &pgconn.PgError{Code: "40001"}), false},
		"unique violation":            {&pgconn.PgError{Code: "23505"}, false},
		"transaction rolled back":     {&pgconn.PgError{Code: "40000"}, false},
		"code quoted in a message":    {&pgconn.PgError{Code: "XX000", Message: "40001"}, false},
		"expired deadline":            {context.DeadlineExceeded, false},
		"no error":                    {nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := IsPostgresRetryable(tc.err); got != tc.want {
				t.Fatalf("IsPostgresRetryable(%v) = %t, want %t", tc.err, got, tc.want)
			}
		})
	}
}

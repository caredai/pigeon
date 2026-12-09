package anonymize

import (
	"context"
	"errors"
	"fmt"
	"io"
	"syscall"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/caredai/pigeon/libs/core"
)

func TestClassify(t *testing.T) {
	for _, tc := range []struct {
		err       error
		transient bool
	}{
		{&pgconn.PgError{Code: "57P01"}, true},
		{&pgconn.PgError{Code: "08006"}, true},
		{&pgconn.PgError{Code: "40001"}, true},
		{&pgconn.PgError{Code: "53300"}, true},
		{&pgconn.PgError{Code: "42P01"}, false}, // undefined_table
		{&pgconn.PgError{Code: "23505"}, false}, // unique_violation
		{io.ErrUnexpectedEOF, true},
		{syscall.ECONNREFUSED, true},
		{context.Canceled, false},
		{errors.New("anon.init() loaded no fake data"), false},
	} {
		got := classify(fmt.Errorf("anonymize: database d: %w", tc.err))
		if errors.Is(got, core.ErrTransient) != tc.transient {
			t.Errorf("%v: transient %v, want %v", tc.err, !tc.transient, tc.transient)
		}
		if !errors.Is(got, tc.err) {
			t.Errorf("%v: lost the cause: %v", tc.err, got)
		}
	}
}

package core

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestOperationStatus(t *testing.T) {
	terminal := []OperationStatus{OperationFinished, OperationSkipped, OperationFailed, OperationCancelled}
	for _, s := range terminal {
		if !s.IsTerminal() {
			t.Errorf("%s should be terminal", s)
		}
	}
	for _, s := range []OperationStatus{OperationScheduling, OperationRunning, OperationError, OperationCancelling} {
		if s.IsTerminal() {
			t.Errorf("%s should not be terminal", s)
		}
	}
	if !OperationSkipped.IsSuccess() || OperationError.IsSuccess() {
		t.Error("IsSuccess")
	}
	// Terminal success and failure states have no way out.
	for _, s := range []OperationStatus{OperationFinished, OperationSkipped, OperationFailed, OperationCancelled} {
		if len(operationTransitions[s]) != 0 {
			t.Errorf("%s has outgoing transitions", s)
		}
	}
}

func TestOperationTransition(t *testing.T) {
	t0 := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	op := Operation{ID: "op1", Status: OperationScheduling, CreatedAt: t0, UpdatedAt: t0}
	for i, next := range []OperationStatus{OperationRunning, OperationError, OperationRunning, OperationFinished} {
		now := t0.Add(time.Duration(i+1) * time.Second)
		if err := op.Transition(next, now); err != nil {
			t.Fatal(err)
		}
		if op.Status != next || !op.UpdatedAt.Equal(now) {
			t.Fatalf("after %s: %+v", next, op)
		}
	}
	if err := op.Transition(OperationRunning, t0); err == nil {
		t.Fatal("finished → running allowed")
	}
	// The stuck-operation sweep may fail any unfinished Operation.
	for _, s := range []OperationStatus{OperationScheduling, OperationRunning, OperationError, OperationCancelling} {
		if !s.CanTransition(OperationFailed) {
			t.Errorf("%s → failed refused", s)
		}
	}
}

func TestOperationHandlerErrors(t *testing.T) {
	if FailOperation(nil) != nil {
		t.Fatal("FailOperation(nil)")
	}
	cause := errors.New("bad spec")
	err := fmt.Errorf("apply: %w", FailOperation(cause))
	if !IsOperationFailure(err) || !errors.Is(err, cause) || err.Error() != "apply: bad spec" {
		t.Fatalf("wrapped failure: %v", err)
	}
	if IsOperationFailure(cause) || IsOperationFailure(ErrOperationSkipped) {
		t.Fatal("plain errors are not failures")
	}
	var got Operation
	h := OperationHandlerFunc(func(_ context.Context, op Operation) error { got = op; return nil })
	if err := h.HandleOperation(context.Background(), Operation{ID: "op1"}); err != nil || got.ID != "op1" {
		t.Fatal("OperationHandlerFunc")
	}
}

func TestOperationRunningToSkipped(t *testing.T) {
	if !OperationRunning.CanTransition(OperationSkipped) || !OperationError.CanTransition(OperationRunning) {
		t.Fatal("transitions")
	}
}

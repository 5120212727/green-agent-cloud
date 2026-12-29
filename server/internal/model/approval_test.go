package model

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestApprovalRequestLifecycle(t *testing.T) {
	runID := uuid.New()
	stepID := "step-1"
	at := time.Unix(100, 0).UTC()
	a, err := NewApprovalRequest(runID, &stepID, "call-1", "write", nil, ApprovalRiskHigh, at)
	if err != nil {
		t.Fatal(err)
	}
	if !a.IsPending() || a.Status != ApprovalPending || string(a.Arguments) != "{}" {
		t.Fatalf("unexpected pending request: %+v", a)
	}
	actor := uuid.New()
	resolved := at.Add(time.Minute)
	if err := a.Resolve(ApprovalApproved, actor, "reviewed", resolved); err != nil {
		t.Fatal(err)
	}
	if a.Status != ApprovalApproved || a.ResolvedAt == nil || *a.ResolvedBy != actor || a.ResolutionReason != "reviewed" {
		t.Fatalf("unexpected resolved request: %+v", a)
	}
	if err := a.Resolve(ApprovalRejected, actor, "again", resolved); !errors.Is(err, ErrApprovalNotPending) {
		t.Fatalf("got %v, want not pending", err)
	}
}

func TestApprovalRequestRejectsInvalidTransitionsAndRisk(t *testing.T) {
	if _, err := NewApprovalRequest(uuid.New(), nil, "call", "exec", nil, ApprovalRisk("unknown"), time.Now()); !errors.Is(err, ErrApprovalInvalidRisk) {
		t.Fatalf("got %v, want invalid risk", err)
	}
	a := ApprovalRequest{Status: ApprovalPending}
	if err := a.Resolve(ApprovalStatus("unknown"), uuid.Nil, "", time.Now()); !errors.Is(err, ErrApprovalInvalidStatus) {
		t.Fatalf("got %v, want invalid status", err)
	}
}

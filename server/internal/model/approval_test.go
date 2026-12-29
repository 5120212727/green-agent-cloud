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
	if a.Status != ApprovalApproved || a.ResolvedAt == nil || a.ResolvedBy == nil || *a.ResolvedBy != actor || a.ResolutionReason == nil || *a.ResolutionReason != "reviewed" {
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

func TestApprovalRequestAudit(t *testing.T) {
	now, actor := time.Now().UTC(), uuid.New()
	if _, err := NewApprovalRequest(uuid.New(), nil, "call", "write", nil, ApprovalRiskHigh, time.Time{}); !errors.Is(err, ErrApprovalInvalidAudit) {
		t.Fatalf("zero request time: %v", err)
	}
	pending := ApprovalRequest{Status: ApprovalPending, RequestedAt: now}
	reason := "reviewed"
	for _, a := range []ApprovalRequest{
		{Status: ApprovalPending, RequestedAt: now, ResolvedBy: &actor},
		{Status: ApprovalPending, RequestedAt: now, ResolvedAt: &now},
		{Status: ApprovalPending, RequestedAt: now, ResolutionReason: &reason},
	} {
		if err := a.Resolve(ApprovalApproved, actor, "", now); !errors.Is(err, ErrApprovalInvalidAudit) {
			t.Fatalf("invalid pending audit: %v", err)
		}
	}
	for _, status := range []ApprovalStatus{ApprovalApproved, ApprovalRejected, ApprovalExpired, ApprovalCancelled} {
		t.Run(string(status), func(t *testing.T) {
			a := pending
			for _, at := range []time.Time{{}, now.Add(-time.Second)} {
				if err := a.Resolve(status, actor, "", at); !errors.Is(err, ErrApprovalInvalidAudit) {
					t.Fatalf("invalid time %v: %v", at, err)
				}
			}
			human := status == ApprovalApproved || status == ApprovalRejected
			who := uuid.Nil
			if human {
				if err := a.Resolve(status, uuid.Nil, "", now); !errors.Is(err, ErrApprovalInvalidAudit) {
					t.Fatalf("missing actor: %v", err)
				}
				who = actor
			}
			if !a.IsPending() || a.ResolvedBy != nil || a.ResolvedAt != nil || a.ResolutionReason != nil {
				t.Fatal("failed resolution mutated request")
			}
			if err := a.Resolve(status, who, "", now); err != nil {
				t.Fatal(err)
			}
			if a.Status != status || a.ResolvedAt == nil || !a.ResolvedAt.Equal(now) || (a.ResolvedBy != nil) != human {
				t.Fatalf("unexpected resolution: %+v", a)
			}
		})
	}
}

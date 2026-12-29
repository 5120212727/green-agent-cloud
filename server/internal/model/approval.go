package model

import (
	"errors"
	"time"

	"github.com/google/uuid"
)

type ApprovalStatus string

const (
	ApprovalPending   ApprovalStatus = "pending"
	ApprovalApproved  ApprovalStatus = "approved"
	ApprovalRejected  ApprovalStatus = "rejected"
	ApprovalExpired   ApprovalStatus = "expired"
	ApprovalCancelled ApprovalStatus = "cancelled"
)

type ApprovalRisk string

const (
	ApprovalRiskLow      ApprovalRisk = "low"
	ApprovalRiskMedium   ApprovalRisk = "medium"
	ApprovalRiskHigh     ApprovalRisk = "high"
	ApprovalRiskCritical ApprovalRisk = "critical"
)

var (
	ErrApprovalNotPending    = errors.New("approval request is not pending")
	ErrApprovalInvalidStatus = errors.New("invalid approval status")
	ErrApprovalInvalidRisk   = errors.New("invalid approval risk")
)

// ApprovalRequest records one tool call waiting for a human decision.
type ApprovalRequest struct {
	ID               uuid.UUID      `gorm:"type:uuid;primaryKey" json:"id"`
	RunID            uuid.UUID      `gorm:"type:uuid;not null;index" json:"run_id"`
	StepID           *string        `json:"step_id,omitempty"`
	ToolCallID       string         `gorm:"not null" json:"tool_call_id"`
	ToolName         string         `gorm:"not null" json:"tool_name"`
	Arguments        []byte         `gorm:"type:jsonb;not null" json:"arguments"`
	RiskLevel        ApprovalRisk   `gorm:"not null" json:"risk_level"`
	Status           ApprovalStatus `gorm:"not null;index" json:"status"`
	RequestedAt      time.Time      `json:"requested_at"`
	ResolvedAt       *time.Time     `json:"resolved_at,omitempty"`
	ResolvedBy       *uuid.UUID     `json:"resolved_by,omitempty"`
	ResolutionReason string         `json:"resolution_reason,omitempty"`
}

func (a ApprovalRequest) IsPending() bool { return a.Status == ApprovalPending }

func NewApprovalRequest(runID uuid.UUID, stepID *string, toolCallID, toolName string, arguments []byte, risk ApprovalRisk, at time.Time) (ApprovalRequest, error) {
	switch risk {
	case ApprovalRiskLow, ApprovalRiskMedium, ApprovalRiskHigh, ApprovalRiskCritical:
	default:
		return ApprovalRequest{}, ErrApprovalInvalidRisk
	}
	if runID == uuid.Nil || toolCallID == "" || toolName == "" {
		return ApprovalRequest{}, errors.New("approval request requires run, tool call and tool name")
	}
	if len(arguments) == 0 {
		arguments = []byte(`{}`)
	}
	return ApprovalRequest{ID: uuid.New(), RunID: runID, StepID: stepID, ToolCallID: toolCallID, ToolName: toolName, Arguments: arguments, RiskLevel: risk, Status: ApprovalPending, RequestedAt: at}, nil
}

func (a *ApprovalRequest) Resolve(status ApprovalStatus, actor uuid.UUID, reason string, at time.Time) error {
	if !a.IsPending() {
		return ErrApprovalNotPending
	}
	switch status {
	case ApprovalApproved, ApprovalRejected, ApprovalExpired, ApprovalCancelled:
	default:
		return ErrApprovalInvalidStatus
	}
	a.Status = status
	a.ResolvedAt = &at
	if actor != uuid.Nil {
		a.ResolvedBy = &actor
	}
	a.ResolutionReason = reason
	return nil
}

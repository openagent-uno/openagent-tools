package domain

import (
	"context"
	"time"
)

// ElicitationAdapter implements one optional, user-mediated round. The host
// persists the opaque State and owns authenticated single-use decisions.
type ElicitationAdapter interface {
	Adapter
	ElicitationAvailable() bool
	InvokeInteractive(context.Context, Invocation) (Result, *ElicitationChallenge, error)
	ResumeInteractive(context.Context, Invocation, []byte, ElicitationDecision) (Result, error)
}

// ElicitationChallenge is an internal suspension. Hosts expose only the form
// text, options and expiry, and store State in encrypted server-side custody.
type ElicitationChallenge struct {
	Message   string
	Question  string
	Options   []ElicitationOption
	State     []byte `json:"-"`
	ExpiresAt time.Time
}

func (ElicitationChallenge) String() string   { return "[redacted elicitation challenge]" }
func (ElicitationChallenge) GoString() string { return "[redacted elicitation challenge]" }

type ElicitationOption struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Allows bool   `json:"allows"`
}

type ElicitationAction string

const (
	ElicitationAccept  ElicitationAction = "accept"
	ElicitationDecline ElicitationAction = "decline"
	ElicitationCancel  ElicitationAction = "cancel"
)

type ElicitationDecision struct {
	Action   ElicitationAction `json:"action"`
	OptionID string            `json:"option_id,omitempty"`
}

// Valid reports whether the single decision has the required shape.
func (decision ElicitationDecision) Valid() bool {
	switch decision.Action {
	case ElicitationAccept:
		return ValidResourceID(decision.OptionID)
	case ElicitationDecline, ElicitationCancel:
		return decision.OptionID == ""
	default:
		return false
	}
}

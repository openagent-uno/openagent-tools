package central

import (
	"context"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/openagent-uno/openagent-tools/packages/connectors"
	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
)

// ElicitationFormV1 opts a request into a single explicit form decision.
const ElicitationFormV1 = "form-v1"

// ElicitationExecutor is an optional, server-owned extension to Executor. It
// must enforce the operation, binding and argument policy of Executor.Invoke.
// InvokeInteractive returns either a result or one challenge. Its opaque state
// must be sufficient for a new process to resume with the same pinned Call.
// ResumeInteractive is called once after durable admission of the decision.
type ElicitationExecutor interface {
	Executor
	InvokeInteractive(context.Context, connectors.Call) (domain.Result, *ElicitationChallenge, error)
	ResumeInteractive(context.Context, connectors.Call, []byte, ElicitationDecision) (domain.Result, error)
}

// ElicitationChallenge never crosses the Central HTTP or runner boundary.
// State may contain provider continuation material and is encrypted at rest.
type ElicitationChallenge struct {
	Message   string
	Question  string
	Options   []ElicitationOption
	State     []byte
	ExpiresAt time.Time
}

func (ElicitationChallenge) String() string   { return "[redacted elicitation challenge]" }
func (ElicitationChallenge) GoString() string { return "[redacted elicitation challenge]" }

type ElicitationOption struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Allows bool   `json:"allows"`
}

// ElicitationForm is the only part of a challenge shown to the host. Message,
// question and labels are untrusted display text.
type ElicitationForm struct {
	ID        string              `json:"id"`
	Message   string              `json:"message"`
	Question  string              `json:"question"`
	Options   []ElicitationOption `json:"options"`
	ExpiresAt time.Time           `json:"expires_at"`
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

// DecideElicitationRequest carries an explicit decision made by a human in the
// authenticated recipient's host session. The enclosing URL pins the
// connection and invocation. The server never accepts a substitute Call.
type DecideElicitationRequest struct {
	Recipient      Recipient           `json:"recipient"`
	ContractSHA256 string              `json:"contract_sha256"`
	GrantRevision  uint64              `json:"grant_revision"`
	ElicitationID  string              `json:"elicitation_id"`
	Decision       ElicitationDecision `json:"decision"`
}

type invocationStatusRequest struct {
	Recipient   Recipient `json:"recipient"`
	Elicitation string    `json:"elicitation,omitempty"`
}

func validElicitationText(text string, limit int, multiline bool) bool {
	if text == "" || len(text) > limit || !utf8.ValidString(text) {
		return false
	}
	hasContent := false
	for _, char := range text {
		if char == '\n' && multiline {
			continue
		}
		if unicode.IsControl(char) || unicode.Is(unicode.Cf, char) {
			return false
		}
		hasContent = hasContent || !unicode.IsSpace(char)
	}
	return hasContent
}

func (form ElicitationForm) valid() bool {
	if !domain.ValidResourceID(form.ID) || form.ExpiresAt.IsZero() ||
		!validElicitationText(form.Message, 4096, true) || !validElicitationText(form.Question, 512, false) ||
		len(form.Options) == 0 || len(form.Options) > 6 {
		return false
	}
	seen := make(map[string]bool, len(form.Options))
	for _, option := range form.Options {
		if !domain.ValidResourceID(option.ID) || !validElicitationText(option.Label, 256, false) || seen[option.ID] {
			return false
		}
		seen[option.ID] = true
	}
	return true
}

func (decision ElicitationDecision) valid() bool {
	switch decision.Action {
	case ElicitationAccept:
		return domain.ValidResourceID(decision.OptionID)
	case ElicitationDecline, ElicitationCancel:
		return decision.OptionID == ""
	default:
		return false
	}
}

func (form ElicitationForm) authorize(decision ElicitationDecision) (allows, valid bool) {
	if !decision.valid() {
		return false, false
	}
	if decision.Action != ElicitationAccept {
		return false, true
	}
	for _, option := range form.Options {
		if option.ID == decision.OptionID {
			return option.Allows, true
		}
	}
	return false, false
}

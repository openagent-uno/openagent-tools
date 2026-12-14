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

// An optional capability check lets a mixed runtime deny an unsupported
// provider before refreshing its credentials or admitting an invocation.
type elicitationSupport interface {
	SupportsElicitation(provider string) bool
}

func executorSupportsElicitation(executor ElicitationExecutor, provider string) bool {
	support, ok := executor.(elicitationSupport)
	return !ok || support.SupportsElicitation(provider)
}

// These aliases preserve the Central Go contract for host executors while the
// optional adapter contract lives at the provider-independent domain boundary.
type ElicitationChallenge = domain.ElicitationChallenge
type ElicitationOption = domain.ElicitationOption

// ElicitationForm is the only part of a challenge shown to the host. Message,
// question and labels are untrusted display text.
type ElicitationForm struct {
	ID        string              `json:"id"`
	Message   string              `json:"message"`
	Question  string              `json:"question"`
	Options   []ElicitationOption `json:"options"`
	ExpiresAt time.Time           `json:"expires_at"`
}

type ElicitationAction = domain.ElicitationAction
type ElicitationDecision = domain.ElicitationDecision

const (
	ElicitationAccept  = domain.ElicitationAccept
	ElicitationDecline = domain.ElicitationDecline
	ElicitationCancel  = domain.ElicitationCancel
)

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

func (form ElicitationForm) authorize(decision ElicitationDecision) (allows, valid bool) {
	if !decision.Valid() {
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

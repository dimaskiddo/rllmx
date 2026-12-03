package rules

import (
	"context"

	contractsvalidation "github.com/goravel/framework/contracts/validation"

	"rllmx/app/platform/text"
)

// Printable refuses a string carrying a control character, C1 included. No
// name, model id or secret may carry one: it lands in a header, a log line or a
// stored value where a control byte changes the meaning.
type Printable struct{}

// Signature is the name a rule string uses.
func (r *Printable) Signature() string { return "printable" }

// Passes reports a value without a control character. A value of another type is
// left to the type rule.
func (r *Printable) Passes(_ context.Context, _ contractsvalidation.Data, val any, _ ...any) bool {
	s, ok := val.(string)
	if !ok {
		return true
	}
	return !text.HasControl(s)
}

// Message is the failure text; the engine fills in the attribute name.
func (r *Printable) Message(context.Context) string {
	return "The :attribute field contains a character that is not allowed."
}

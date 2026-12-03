package rules

import (
	"context"
	"strconv"

	contractsvalidation "github.com/goravel/framework/contracts/validation"
)

// MaxBytes refuses a string longer than its parameter counts in bytes. The
// framework's own length rules count runes, and the caps this program documents
// are bytes because they bound stored values and log lines.
type MaxBytes struct{}

// Signature is the name a rule string uses.
func (r *MaxBytes) Signature() string { return "max_bytes" }

// Passes reports a value inside the parameter's byte budget. A value of another
// type is left to the type rule.
func (r *MaxBytes) Passes(_ context.Context, _ contractsvalidation.Data, val any, options ...any) bool {
	s, ok := val.(string)
	if !ok {
		return true
	}
	if len(options) == 0 {
		return false
	}
	limit, err := strconv.Atoi(optionText(options[0]))
	if err != nil || limit < 0 {
		return false
	}
	return len(s) <= limit
}

// Message is the failure text; the engine fills in the attribute name.
func (r *MaxBytes) Message(context.Context) string {
	return "The :attribute field is too long."
}

// optionText reads one rule parameter, which the parser hands over as text.
func optionText(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

package http

import (
	"sort"

	contractshttp "github.com/goravel/framework/contracts/http"
	"github.com/goravel/framework/validation"

	"rllmx/app/platform/failure"
	"rllmx/app/rules"
)

// Check runs rules over a decoded request body and answers 400 with the first
// failure. The decoded value is checked, not the request map, so a body field
// missing from the body cannot be supplied by a query parameter of the same
// name. true means the handler may go on. A body field that carries raw JSON
// must be cleared first: the framework turns each byte of it into a boxed value.
func Check(ctx contractshttp.Context, data any, checks map[string]any, attrs map[string]string) bool {
	v, err := rules.Engine().Make(ctx.Context(), data, checks, validation.Attributes(attrs))
	if err != nil {
		// A rule string or a data type the engine cannot read is a defect in
		// the handler, not in the request.
		failure.WriteFor(ctx.Response().Writer(), ctx.Request().Origin(), 500, "")
		return false
	}
	if !v.Fails() {
		return true
	}
	failure.WriteFor(ctx.Response().Writer(), ctx.Request().Origin(), 400, firstFailure(v.Errors().All()))
	return false
}

// firstFailure names the first field in sorted order. Every rule string starts
// with bail, so a field records one message and the answer is stable.
func firstFailure(all map[string]map[string]string) string {
	fields := make([]string, 0, len(all))
	for field := range all {
		fields = append(fields, field)
	}
	sort.Strings(fields)
	for _, field := range fields {
		names := make([]string, 0, len(all[field]))
		for name := range all[field] {
			names = append(names, name)
		}
		sort.Strings(names)
		if len(names) > 0 {
			return all[field][names[0]]
		}
	}
	return "Invalid request body"
}

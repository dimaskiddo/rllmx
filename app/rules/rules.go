// Package rules holds the input rules the dashboard's request bodies share and
// the validator that runs them.
package rules

import (
	"sync"

	contractsvalidation "github.com/goravel/framework/contracts/validation"
	"github.com/goravel/framework/validation"
)

// Engine is the validator every request body is checked with. A rule set never
// changes after start, so it is built once; registration through the application
// builder is not used because a controller test runs a driver route without an
// application.
var Engine = sync.OnceValue(func() contractsvalidation.Validation {
	v := validation.NewValidation()
	if err := v.AddRules([]contractsvalidation.Rule{&MaxBytes{}, &Printable{}}); err != nil {
		panic(err)
	}
	return v
})

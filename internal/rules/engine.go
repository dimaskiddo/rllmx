package rules

import (
	"math"
	"reflect"
	"regexp"
	"strconv"
	"sync"

	"github.com/go-playground/validator/v10"

	"github.com/dimaskiddo/rllmx/internal/platform/text"
)

// engine is the validator the rule strings are translated to. The tags this
// package adds are the checks a general library does not carry; everything else
// is the library's own.
var engine = sync.OnceValue(func() *validator.Validate {
	v := validator.New()
	v.RegisterValidation("max_bytes", func(fl validator.FieldLevel) bool {
		limit, err := strconv.Atoi(fl.Param())
		if err != nil {
			return false
		}
		return len(fl.Field().String()) <= limit
	})
	v.RegisterValidation("printable", func(fl validator.FieldLevel) bool {
		return !text.HasControl(fl.Field().String())
	})
	v.RegisterValidation("string_type", func(fl validator.FieldLevel) bool {
		return fl.Field().Kind() == reflect.String
	})
	v.RegisterValidation("integer_type", func(fl validator.FieldLevel) bool {
		switch fl.Field().Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			return true
		case reflect.Float32, reflect.Float64:
			// A JSON number decoded into an any is always a float64.
			f := fl.Field().Float()
			return f == math.Trunc(f)
		}
		return false
	})
	v.RegisterValidation("array_type", func(fl validator.FieldLevel) bool {
		k := fl.Field().Kind()
		return k == reflect.Slice || k == reflect.Array
	})
	v.RegisterValidation("regex_match", func(fl validator.FieldLevel) bool {
		re, err := regexp.Compile(fl.Param())
		if err != nil {
			return false
		}
		return re.MatchString(fl.Field().String())
	})
	return v
})

// Package rules checks a decoded dashboard body against the rule strings its
// route declares. The rules are the handful this program documents; an
// unknown one is a defect in the handler, reported apart from a bad request.
package rules

import (
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Check returns the first failure in sorted field order as the message the
// dashboard shows, or "" when every rule passed. known is false when a rule
// string names something this package does not implement, which is a bug in the
// handler rather than in the request.
func Check(data any, checks map[string]any, attrs map[string]string) (msg string, known bool) {
	keys := make([]string, 0, len(checks))
	for k := range checks {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		ruleList := strings.Split(fmt.Sprint(checks[key]), "|")
		if strings.HasSuffix(key, ".*") {
			base := strings.TrimSuffix(key, ".*")
			baseValue, _ := lookup(data, base)
			m, ok := checkEach(baseValue, ruleList, attrName(attrs, base))
			if !ok {
				return "", false
			}
			if m != "" {
				return m, true
			}
			continue
		}
		v, present := lookup(data, key)
		m, ok := checkOne(v, present, ruleList, attrName(attrs, key))
		if !ok {
			return "", false
		}
		if m != "" {
			return m, true
		}
	}
	return "", true
}

func attrName(attrs map[string]string, key string) string {
	if a, ok := attrs[key]; ok {
		return a
	}
	return key
}

// lookup reads a json field by name from a decoded struct or a query map.
func lookup(data any, key string) (any, bool) {
	v := reflect.ValueOf(data)
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return nil, false
		}
		v = v.Elem()
	}
	if !v.IsValid() {
		return nil, false
	}
	switch v.Kind() {
	case reflect.Map:
		mv := v.MapIndex(reflect.ValueOf(key))
		if !mv.IsValid() {
			return nil, false
		}
		return mv.Interface(), true
	case reflect.Struct:
		t := v.Type()
		for i := 0; i < t.NumField(); i++ {
			name := strings.Split(t.Field(i).Tag.Get("json"), ",")[0]
			if name == key {
				return v.Field(i).Interface(), true
			}
		}
	}
	return nil, false
}

// checkEach applies a wildcard's rules to every element of its slice.
func checkEach(v any, ruleList []string, attr string) (string, bool) {
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return "", true
		}
		rv = rv.Elem()
	}
	if !rv.IsValid() || (rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array) {
		return "", true
	}
	for i := 0; i < rv.Len(); i++ {
		m, ok := checkOne(rv.Index(i).Interface(), true, ruleList, fmt.Sprintf("%s.%d", attr, i))
		if !ok {
			return "", false
		}
		if m != "" {
			return m, true
		}
	}
	return "", true
}

// checkOne runs one field's rule list. A rule that does not apply is skipped:
// sometimes and nullable skip an absent or empty value, and every other rule
// leaves a value of another type to the rule that checks the type.
func checkOne(v any, present bool, ruleList []string, attr string) (string, bool) {
	for _, raw := range ruleList {
		name, _, _ := strings.Cut(strings.TrimSpace(raw), ":")
		if name == "" || name == "bail" {
			continue
		}
		// sometimes means "only when the body carries it": a decoded struct cannot
		// tell a missing field from an empty one, so an empty value skips the rest.
		if name == "sometimes" && isEmpty(v) {
			return "", true
		}
		if name == "nullable" && (!present || v == nil) {
			return "", true
		}
	}
	for _, raw := range ruleList {
		name, param, _ := strings.Cut(strings.TrimSpace(raw), ":")
		msg, ok, failed := apply(v, name, param, attr)
		if !ok {
			return "", false
		}
		if failed {
			return msg, true
		}
	}
	return "", true
}

// apply runs one rule. The third result is whether the value failed it; the
// second is false for a rule this package does not implement. The check itself
// is the validator library's; the message is this package's, so the dashboard's
// text does not move with the library's translations.
func apply(v any, name, param, attr string) (msg string, known, failed bool) {
	v = unwrap(v)
	if name == "" || name == "bail" || name == "sometimes" || name == "nullable" {
		return "", true, false
	}
	if name == "regex" {
		// A pattern's own commas would split a library tag parameter, so the
		// expression is compiled here.
		re, err := regexp.Compile(param)
		if err != nil {
			return "", false, false
		}
		s, ok := v.(string)
		if ok && !re.MatchString(s) {
			return failure(name, param, attr, v), true, true
		}
		return "", true, false
	}
	tag, known := tagFor(name, param)
	if !known {
		return "", false, false
	}
	if v == nil {
		return failure(name, param, attr, v), true, name == "required"
	}
	if err := engine().Var(v, tag); err == nil {
		return "", true, false
	}
	return failure(name, param, attr, v), true, true
}

// tagFor translates one rule into the library's tag.
func tagFor(name, param string) (string, bool) {
	switch name {
	case "required", "printable":
		return name, true
	case "string":
		return "string_type", true
	case "integer":
		return "integer_type", true
	case "boolean":
		return "boolean", true
	case "array":
		return "array_type", true
	case "max_bytes", "max":
		return name + "=" + param, true
	case "starts_with":
		return "startswith=" + param, true
	case "in":
		return "oneof=" + strings.Join(strings.Split(param, ","), " "), true
	case "between":
		lo, hi, ok := strings.Cut(param, ",")
		if !ok {
			return "", false
		}
		return "gte=" + strings.TrimSpace(lo) + ",lte=" + strings.TrimSpace(hi), true
	}
	return "", false
}

// failure is the message for a rule that did not pass, in the wording the
// dashboard has always answered with.
func failure(name, param, attr string, v any) string {
	switch name {
	case "required":
		return f("The %s field is required.", attr)
	case "string":
		return f("The %s field must be a string.", attr)
	case "integer":
		return f("The %s field must be an integer.", attr)
	case "boolean":
		return f("The %s field must be true or false.", attr)
	case "array":
		return f("The %s field must be an array.", attr)
	case "in":
		return f("The selected %s is invalid.", attr)
	case "starts_with":
		return f("The %s field must start with one of the following: %s.", attr, param)
	case "max_bytes":
		return f("The %s field is too long.", attr)
	case "printable":
		return f("The %s field contains a character that is not allowed.", attr)
	case "regex":
		return f("The %s field format is invalid.", attr)
	case "max":
		n, _ := strconv.Atoi(param)
		if isSlice(v) {
			return f("The %s field must not have more than %d items.", attr, n)
		}
		if _, ok := unwrap(v).(string); ok {
			return f("The %s field must not be greater than %d characters.", attr, n)
		}
		return f("The %s field must not be greater than %d.", attr, n)
	case "between":
		lo, hi := bounds(param)
		return f("The %s field must be between %d and %d.", attr, lo, hi)
	}
	return f("The %s field is invalid.", attr)
}

func f(format string, args ...any) string { return fmt.Sprintf(format, args...) }

// bounds reads a between rule's two numbers.
func bounds(param string) (int, int) {
	lo, hi, _ := strings.Cut(param, ",")
	a, _ := strconv.Atoi(strings.TrimSpace(lo))
	b, _ := strconv.Atoi(strings.TrimSpace(hi))
	return a, b
}

// unwrap returns what a pointer points at, or nil for a nil pointer, so a type
// rule reads the value and not its box.
func unwrap(v any) any {
	rv := reflect.ValueOf(v)
	for rv.IsValid() && (rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface) {
		if rv.IsNil() {
			return nil
		}
		rv = rv.Elem()
	}
	if !rv.IsValid() {
		return nil
	}
	return rv.Interface()
}

// isEmpty reports a value the body did not carry: nil, an empty string, an
// empty slice or map, a zero number.
func isEmpty(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Interface:
		if rv.IsNil() {
			return true
		}
		return isEmpty(rv.Elem().Interface())
	case reflect.Slice, reflect.Map, reflect.String:
		return rv.Len() == 0
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return rv.Int() == 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return rv.Uint() == 0
	case reflect.Float32, reflect.Float64:
		return rv.Float() == 0
	}
	return false
}

func isSlice(v any) bool {
	rv := reflect.ValueOf(unwrap(v))
	if !rv.IsValid() {
		return false
	}
	return rv.Kind() == reflect.Slice || rv.Kind() == reflect.Array
}

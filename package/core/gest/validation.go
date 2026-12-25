package gest

import (
	"errors"
	"reflect"
	"strings"

	"github.com/go-playground/validator/v10"
)

// FieldError describes one invalid field. It is sent to callers in Details.
type FieldError struct {
	Field   string `json:"field"`
	Rule    string `json:"rule"`
	Message string `json:"message"`
}

// Validator validates decoded input. in is always a pointer.
type Validator interface {
	Validate(in any) error
}

type structValidator struct{ v *validator.Validate }

// NewValidator creates the default Validator, driven by `validate` struct tags.
func NewValidator(v *validator.Validate) Validator {
	v.RegisterTagNameFunc(func(f reflect.StructField) string {
		for _, tag := range []string{"json", "param", "query", "header"} {
			if name, _, _ := strings.Cut(f.Tag.Get(tag), ","); name != "" && name != "-" {
				return name
			}
		}
		return f.Name
	})
	return structValidator{v}
}

func (s structValidator) Validate(in any) error {
	v := reflect.ValueOf(in)
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return nil
		}
		v = v.Elem()
	}
	var err error
	switch v.Kind() {
	case reflect.Struct:
		err = s.v.Struct(v.Interface())
	case reflect.Slice, reflect.Array, reflect.Map:
		elem := v.Type().Elem()
		for elem.Kind() == reflect.Pointer {
			elem = elem.Elem()
		}
		if elem.Kind() == reflect.Struct {
			err = s.v.Var(v.Interface(), "dive")
		}
	}
	if err == nil {
		return nil
	}
	var fields validator.ValidationErrors
	if !errors.As(err, &fields) {
		return err // a broken validate tag is a bug, not bad input
	}
	details := make([]FieldError, len(fields))
	for i, f := range fields {
		name := f.Namespace()
		if _, rest, ok := strings.Cut(name, "."); ok {
			name = rest
		}
		rule := f.Tag()
		if f.Param() != "" {
			rule += "=" + f.Param()
		}
		details[i] = FieldError{Field: name, Rule: rule, Message: name + " failed on " + rule}
	}
	return BadInput("validation failed").WithDetails(details)
}

package api

import (
	"errors"
	"reflect"
	"strings"

	"github.com/go-playground/validator/v10"
	"github.com/gofiber/fiber/v3"
)

type validatorCtxKey struct{}

var validatorKey = validatorCtxKey{}

// Validator validates request structs and maps custom validation tags to
// human-readable field messages.
type Validator struct {
	v        *validator.Validate
	ruleMsgs map[string]string
}

// NewValidator returns an isolated Validator configured to report JSON field names.
func NewValidator() *Validator {
	x := validator.New(validator.WithRequiredStructEnabled())
	// report JSON field names, not Go names
	x.RegisterTagNameFunc(func(f reflect.StructField) string {
		n := strings.SplitN(f.Tag.Get("json"), ",", 2)[0]
		if n == "-" {
			return ""
		}
		return n
	})
	return &Validator{v: x, ruleMsgs: map[string]string{}}
}

var defaultValidator = NewValidator()

// WithValidator attaches val to the Fiber request context for Bind[T].
func WithValidator(val *Validator) fiber.Handler {
	return func(c fiber.Ctx) error {
		c.Locals(validatorKey, val)
		return c.Next()
	}
}

// Register adds a string validation tag usable in `validate` struct tags,
// reported with message on failure. Call before serving.
func (val *Validator) Register(tag string, ok func(string) bool, message string) {
	val.v.RegisterValidation(tag, func(fl validator.FieldLevel) bool { return ok(fl.Field().String()) })
	val.ruleMsgs[tag] = message
}

// Struct validates in and returns a 422 validation_failed *Error on field errors.
func (val *Validator) Struct(in any) error {
	err := val.v.Struct(in)
	if err == nil {
		return nil
	}
	var ve validator.ValidationErrors
	if errors.As(err, &ve) {
		fields := make([]FieldError, 0, len(ve))
		for _, e := range ve {
			fields = append(fields, FieldError{Field: fieldPath(reflect.TypeOf(in), e), Message: val.msg(e)})
		}
		return &Error{Status: fiber.StatusUnprocessableEntity, Code: "validation_failed", Message: "validation failed", Fields: fields}
	}
	return err
}

// fieldPath returns the JSON-facing field path for e, omitting untagged
// anonymous embedded struct names so it matches encoding/json flattening.
func fieldPath(root reflect.Type, e validator.FieldError) string {
	nsParts := strings.Split(e.Namespace(), ".")
	snParts := strings.Split(e.StructNamespace(), ".")
	if len(nsParts) <= 1 || len(nsParts) != len(snParts) {
		_, name, _ := strings.Cut(e.Namespace(), ".")
		return name
	}
	cur := root
	var out []string
	for i := 1; i < len(snParts); i++ {
		for cur != nil && (cur.Kind() == reflect.Pointer || cur.Kind() == reflect.Slice || cur.Kind() == reflect.Array || cur.Kind() == reflect.Map) {
			cur = cur.Elem()
		}
		if cur == nil || cur.Kind() != reflect.Struct {
			out = append(out, nsParts[i:]...)
			break
		}
		base, _, _ := strings.Cut(snParts[i], "[")
		f, ok := cur.FieldByName(base)
		if !ok {
			out = append(out, nsParts[i:]...)
			break
		}
		tagName := strings.SplitN(f.Tag.Get("json"), ",", 2)[0]
		if !f.Anonymous || tagName != "" {
			out = append(out, nsParts[i])
		}
		cur = f.Type
	}
	return strings.Join(out, ".")
}

func (val *Validator) msg(e validator.FieldError) string {
	if m, ok := val.ruleMsgs[e.Tag()]; ok {
		return m
	}
	switch e.Tag() {
	case "required":
		return "is required"
	case "min":
		return "must be at least " + e.Param()
	case "max":
		return "must be at most " + e.Param()
	case "fqdn":
		return "must be a valid domain name"
	case "oneof":
		return "must be one of: " + e.Param()
	default:
		return "is invalid (" + e.Tag() + ")"
	}
}

// Bind decodes the JSON body into T and validates it. Failures become 400/422 API errors.
func Bind[T any](c fiber.Ctx) (T, error) {
	var in T
	if err := c.Bind().JSON(&in); err != nil {
		return in, Err(fiber.StatusBadRequest, "bad_json", "request body must be valid JSON")
	}
	val, _ := c.Locals(validatorKey).(*Validator)
	if val == nil {
		val = defaultValidator
	}
	if err := val.Struct(in); err != nil {
		return in, err
	}
	return in, nil
}

// Register adds a string validation tag to the package default validator.
func Register(tag string, ok func(string) bool, message string) {
	defaultValidator.Register(tag, ok, message)
}

// FieldErr returns a 422 validation_failed *Error for a single field.
func FieldErr(field, message string) *Error {
	return &Error{
		Status:  fiber.StatusUnprocessableEntity,
		Code:    "validation_failed",
		Message: "validation failed",
		Fields:  []FieldError{{Field: field, Message: message}},
	}
}

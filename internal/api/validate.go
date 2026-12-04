package api

import (
	"errors"
	"reflect"
	"strings"

	"github.com/go-playground/validator/v10"
	"github.com/gofiber/fiber/v3"
)

var v = func() *validator.Validate {
	x := validator.New(validator.WithRequiredStructEnabled())
	// report JSON field names, not Go names
	x.RegisterTagNameFunc(func(f reflect.StructField) string {
		n := strings.SplitN(f.Tag.Get("json"), ",", 2)[0]
		if n == "-" {
			return ""
		}
		return n
	})
	return x
}()

// Bind decodes the JSON body into T and validates it. Failures become 400/422 API errors.
func Bind[T any](c fiber.Ctx) (T, error) {
	var in T
	if err := c.Bind().JSON(&in); err != nil {
		return in, Err(fiber.StatusBadRequest, "bad_json", "request body must be valid JSON")
	}
	if err := v.Struct(in); err != nil {
		var ve validator.ValidationErrors
		if errors.As(err, &ve) {
			fields := make([]FieldError, 0, len(ve))
			for _, e := range ve {
				// "req.redirects[0].from" -> "redirects[0].from"
				_, name, _ := strings.Cut(e.Namespace(), ".")
				fields = append(fields, FieldError{Field: name, Message: msg(e)})
			}
			return in, &Error{Status: fiber.StatusUnprocessableEntity, Code: "validation_failed", Message: "validation failed", Fields: fields}
		}
		return in, err
	}
	return in, nil
}

var ruleMsgs = map[string]string{}

// Register adds a string validation tag usable in `validate` struct tags,
// reported with message on failure. Call before serving.
func Register(tag string, ok func(string) bool, message string) {
	v.RegisterValidation(tag, func(fl validator.FieldLevel) bool { return ok(fl.Field().String()) })
	ruleMsgs[tag] = message
}

func msg(e validator.FieldError) string {
	if m, ok := ruleMsgs[e.Tag()]; ok {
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

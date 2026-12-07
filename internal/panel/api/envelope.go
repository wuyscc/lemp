// Package api holds the shared HTTP contract: response envelope, errors, list queries, validation.
package api

import (
	"errors"

	"github.com/gofiber/fiber/v3"
)

type Meta struct {
	Page       int `json:"page"`
	PerPage    int `json:"per_page"`
	Total      int `json:"total"`
	TotalPages int `json:"total_pages"`
}

type FieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

type Error struct {
	Code    string       `json:"code"`
	Message string       `json:"message"`
	Fields  []FieldError `json:"fields,omitempty"`
	Status  int          `json:"-"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

type Envelope struct {
	Data  any    `json:"data"`
	Meta  *Meta  `json:"meta,omitempty"`
	Error *Error `json:"error"`
}

func OK(c fiber.Ctx, data any) error { return c.JSON(Envelope{Data: data}) }

func List(c fiber.Ctx, data any, q ListQuery, total int) error {
	return c.JSON(Envelope{Data: data, Meta: q.Meta(total)})
}

func Err(status int, code, msg string) *Error {
	return &Error{Status: status, Code: code, Message: msg}
}

// ErrorHandler is the single place errors become responses.
func ErrorHandler(c fiber.Ctx, err error) error {
	var ae *Error
	var fe *fiber.Error
	switch {
	case errors.As(err, &ae):
	case errors.As(err, &fe):
		ae = Err(fe.Code, "http_error", fe.Message)
	default:
		ae = Err(fiber.StatusInternalServerError, "internal", "internal error")
	}
	return c.Status(ae.Status).JSON(Envelope{Error: ae})
}

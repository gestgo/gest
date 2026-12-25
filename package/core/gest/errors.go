package gest

import (
	"context"
	"errors"
	"fmt"
)

// Code classifies an error independently of the transport that reports it.
type Code string

// Error codes understood by every transport.
const (
	CodeBadInput        Code = "bad_input"
	CodeUnauthorized    Code = "unauthorized"
	CodeForbidden       Code = "forbidden"
	CodeNotFound        Code = "not_found"
	CodeConflict        Code = "conflict"
	CodeTooManyRequests Code = "too_many_requests"
	CodeUnavailable     Code = "unavailable"
	CodeTimeout         Code = "timeout"
	CodeInternal        Code = "internal"
)

// Error is the error type transports translate to their own format.
// Message and Details are sent to callers; the wrapped cause is only logged.
type Error struct {
	Code    Code   `json:"code"`
	Message string `json:"message"`
	Details any    `json:"details,omitempty"`
	cause   error
}

func (e *Error) Error() string {
	if e.cause != nil {
		return fmt.Sprintf("%s: %s: %v", e.Code, e.Message, e.cause)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// Unwrap returns the cause.
func (e *Error) Unwrap() error { return e.cause }

// Wrap returns a copy of e with an internal cause attached.
func (e *Error) Wrap(cause error) *Error {
	c := *e
	c.cause = cause
	return &c
}

// WithDetails returns a copy of e with details that are sent to the caller.
func (e *Error) WithDetails(details any) *Error {
	c := *e
	c.Details = details
	return &c
}

// Retryable reports whether an asynchronous transport should deliver again.
func (e *Error) Retryable() bool {
	switch e.Code {
	case CodeInternal, CodeUnavailable, CodeTimeout, CodeTooManyRequests:
		return true
	default:
		return false
	}
}

// NewError creates an Error.
func NewError(code Code, format string, args ...any) *Error {
	msg := format
	if len(args) > 0 {
		msg = fmt.Sprintf(format, args...)
	}
	return &Error{Code: code, Message: msg}
}

// BadInput reports invalid input.
func BadInput(format string, args ...any) *Error { return NewError(CodeBadInput, format, args...) }

// Unauthorized reports a caller that is not authenticated.
func Unauthorized(format string, args ...any) *Error {
	return NewError(CodeUnauthorized, format, args...)
}

// Forbidden reports a caller that lacks permission.
func Forbidden(format string, args ...any) *Error { return NewError(CodeForbidden, format, args...) }

// NotFound reports a missing resource.
func NotFound(format string, args ...any) *Error { return NewError(CodeNotFound, format, args...) }

// Conflict reports a conflicting state.
func Conflict(format string, args ...any) *Error { return NewError(CodeConflict, format, args...) }

// Unavailable reports a dependency that is temporarily unavailable.
func Unavailable(format string, args ...any) *Error {
	return NewError(CodeUnavailable, format, args...)
}

// AsError converts any error to *Error. Errors that did not originate from
// gest are hidden behind a generic message so internals never reach callers.
func AsError(err error) *Error {
	if err == nil {
		return nil
	}
	var e *Error
	if errors.As(err, &e) && e != nil {
		return e
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return NewError(CodeTimeout, "deadline exceeded").Wrap(err)
	}
	if errors.Is(err, context.Canceled) {
		return NewError(CodeUnavailable, "request cancelled").Wrap(err)
	}
	return NewError(CodeInternal, "internal error").Wrap(err)
}

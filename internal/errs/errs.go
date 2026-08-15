// Package errs defines the application error type and the unified error
// response shape returned by every API endpoint.
package errs

import (
	"errors"
	"fmt"
)

// Error codes exposed in the JSON error envelope.
const (
	CodeInvalid    = "invalid_request"
	CodeValidation = "validation"
	CodeNotFound   = "not_found"
	CodeConflict   = "conflict"
	CodeInternal   = "internal_error"
	// Plan-change aliases keep the public error taxonomy explicit while
	// retaining the existing HTTP semantics for validation and conflicts.
	CodePlanChangeConflict   = CodeConflict
	CodeChangeReasonRequired = CodeValidation
)

type AppError struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *AppError) Error() string { return fmt.Sprintf("%s: %s", e.Code, e.Message) }

func As(err error) (*AppError, bool) {
	var ae *AppError
	if errors.As(err, &ae) {
		return ae, true
	}
	return nil, false
}

func Invalid(format string, a ...any) *AppError {
	return &AppError{Status: 400, Code: CodeInvalid, Message: fmt.Sprintf(format, a...)}
}
func Validation(format string, a ...any) *AppError {
	return &AppError{Status: 422, Code: CodeValidation, Message: fmt.Sprintf(format, a...)}
}
func NotFound(format string, a ...any) *AppError {
	return &AppError{Status: 404, Code: CodeNotFound, Message: fmt.Sprintf(format, a...)}
}
func Conflict(format string, a ...any) *AppError {
	return &AppError{Status: 409, Code: CodeConflict, Message: fmt.Sprintf(format, a...)}
}
func Internal(format string, a ...any) *AppError {
	return &AppError{Status: 500, Code: CodeInternal, Message: fmt.Sprintf(format, a...)}
}

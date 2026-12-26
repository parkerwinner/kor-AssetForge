package apperrors

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/go-playground/validator/v10"
)

// FieldError represents a single field-level validation failure.
type FieldError struct {
	Field   string `json:"field"`
	Tag     string `json:"tag"`
	Message string `json:"message"`
}

// ValidationErrorResponse is the structured 400 Bad Request payload.
type ValidationErrorResponse struct {
	Code    ErrorCode    `json:"code"`
	Message string       `json:"message"`
	Status  int          `json:"status"`
	Errors  []FieldError `json:"errors,omitempty"`
}

// NewValidationErrorResponse converts a validator.ValidationErrors or binding
// error into a 400 response. (Named distinctly from NewValidationError in
// errors.go, which builds an *AppError; Go has no overloads, so the previous
// duplicate name did not compile.)
func NewValidationErrorResponse(err error) ValidationErrorResponse {
	resp := ValidationErrorResponse{
		Code:    CodeValidationFailed,
		Message: "Request validation failed",
		Status:  http.StatusBadRequest,
	}

	var valErrs validator.ValidationErrors
	if errors.As(err, &valErrs) {
		resp.Errors = make([]FieldError, 0, len(valErrs))
		for _, fe := range valErrs {
			resp.Errors = append(resp.Errors, FieldError{
				Field:   fe.Field(),
				Tag:     fe.Tag(),
				Message: formatFieldMessage(fe),
			})
		}
		return resp
	}

	if err != nil {
		resp.Errors = []FieldError{{
			Field:   "body",
			Tag:     "invalid_json",
			Message: err.Error(),
		}}
	}
	return resp
}

func formatFieldMessage(fe validator.FieldError) string {
	switch fe.Tag() {
	case "required":
		return fmt.Sprintf("%s is required", fe.Field())
	case "email":
		return fmt.Sprintf("%s must be a valid email address", fe.Field())
	case "url":
		return fmt.Sprintf("%s must be a valid URL", fe.Field())
	case "stellar_address":
		return fmt.Sprintf("%s must be a valid Stellar Ed25519 public key", fe.Field())
	case "stellar_asset_code", "asset_code":
		return fmt.Sprintf("%s must be 1-12 alphanumeric characters", fe.Field())
	default:
		if fe.Param() != "" {
			return fmt.Sprintf("%s failed %s (%s)", fe.Field(), fe.Tag(), fe.Param())
		}
		return fmt.Sprintf("%s failed %s validation", fe.Field(), fe.Tag())
	}
}

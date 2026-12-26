package middleware

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/parkerwinner/kor-AssetForge/apperrors"
	"github.com/parkerwinner/kor-AssetForge/validator"
)

const ValidatedBodyKey = "validated_body"

func abortValidation(c *gin.Context, err error) {
	c.AbortWithStatusJSON(http.StatusBadRequest, apperrors.NewValidationErrorResponse(err))
}

func isStateChanging(method string) bool {
	return method == http.MethodPost || method == http.MethodPut || method == http.MethodPatch
}

// readAndRestoreBody reads the whole body and puts it back so downstream
// handlers can bind it again exactly as before.
func readAndRestoreBody(c *gin.Context) ([]byte, error) {
	if c.Request.Body == nil {
		return nil, nil
	}
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		return nil, err
	}
	c.Request.Body = io.NopCloser(bytes.NewReader(body))
	c.Request.ContentLength = int64(len(body))
	return body, nil
}

// ValidateRequestBody is the global guard for state-changing requests: a
// JSON body that is present must be syntactically valid JSON and a JSON
// object or array. Malformed bodies and scalars/null (which unmarshal
// into zero structs and previously surfaced as downstream 500s) are
// rejected with 400 before any handler runs.
//
// Empty bodies pass: some action endpoints legitimately take none, and
// routes that require a body enforce it with ValidateBody. Non-JSON
// content types pass: RequireJSON already rejects them where required.
func ValidateRequestBody() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !isStateChanging(c.Request.Method) {
			c.Next()
			return
		}
		if !strings.HasPrefix(strings.ToLower(c.GetHeader("Content-Type")), "application/json") {
			c.Next()
			return
		}
		body, err := readAndRestoreBody(c)
		if err != nil {
			abortValidation(c, errors.New("failed to read request body"))
			return
		}
		trimmed := bytes.TrimSpace(body)
		if len(trimmed) == 0 {
			c.Next()
			return
		}
		if !json.Valid(trimmed) {
			var raw json.RawMessage
			if decodeErr := json.Unmarshal(trimmed, &raw); decodeErr != nil {
				abortValidation(c, decodeErr)
				return
			}
			abortValidation(c, errors.New("request body is not valid JSON"))
			return
		}
		if trimmed[0] != '{' && trimmed[0] != '[' {
			abortValidation(c, errors.New("request body must be a JSON object"))
			return
		}
		c.Next()
	}
}

// ValidateBody binds JSON into a new instance of T, validates it using
// go-playground/validator, sanitizes string fields, and aborts with 400
// Bad Request if validation fails. The body is restored afterwards so the
// handler can bind it again unchanged; the validated value is stored under
// ValidatedBodyKey.
func ValidateBody[T any]() gin.HandlerFunc {
	return func(c *gin.Context) {
		// Register custom tags (stellar_address, asset_code, ...) on gin's
		// binding engine before binding, so ShouldBindJSON cannot panic on
		// an unregistered tag when validator.Init() has not run yet. A
		// duplicate-registration error just means Init already ran.
		_ = validator.Init()

		body, err := readAndRestoreBody(c)
		if err != nil {
			abortValidation(c, errors.New("failed to read request body"))
			return
		}
		if len(bytes.TrimSpace(body)) == 0 {
			abortValidation(c, errors.New("request body is required"))
			return
		}

		var payload T
		if err := c.ShouldBindJSON(&payload); err != nil {
			abortValidation(c, err)
			return
		}
		// ShouldBindJSON consumed the restored body; restore it again for
		// the handler.
		c.Request.Body = io.NopCloser(bytes.NewReader(body))
		c.Request.ContentLength = int64(len(body))

		validator.SanitizeStruct(&payload)
		if err := validator.ValidateStruct(&payload); err != nil {
			abortValidation(c, err)
			return
		}

		c.Set(ValidatedBodyKey, payload)
		c.Next()
	}
}

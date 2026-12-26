package middleware

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/parkerwinner/kor-AssetForge/models"
	"github.com/stretchr/testify/assert"
)

type testPayload struct {
	Email   string `json:"email" binding:"required,email"`
	Address string `json:"address" binding:"required,stellar_address"`
}

func TestValidateBody_InvalidRequestsReturn400(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/test", ValidateBody[testPayload](), func(c *gin.Context) {
		c.Status(http.StatusOK)
	})

	// Missing required fields
	req := httptest.NewRequest(http.MethodPost, "/test", bytes.NewBufferString(`{}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusBadRequest, w.Code)

	// Invalid JSON syntax
	reqBad := httptest.NewRequest(http.MethodPost, "/test", bytes.NewBufferString(`{invalid`))
	reqBad.Header.Set("Content-Type", "application/json")
	wBad := httptest.NewRecorder()
	r.ServeHTTP(wBad, reqBad)
	assert.Equal(t, http.StatusBadRequest, wBad.Code)
}


const validStellarAddress = "GCNIPSNVY5VAEAP3YNQWF7ZARHP5FZRE33XJO5CV7RET7XCZX3JGVUPE"

func validationRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(ValidateRequestBody())
	r.POST("/auth/register", ValidateBody[models.RegisterRequest](), func(c *gin.Context) {
		// The handler can still bind the restored body itself.
		var req models.RegisterRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		value, exists := c.Get(ValidatedBodyKey)
		validated, ok := value.(models.RegisterRequest)
		if !exists || !ok || validated.Email != req.Email {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "validated body missing"})
			return
		}
		c.JSON(http.StatusCreated, gin.H{"email": req.Email})
	})
	r.POST("/action", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})
	r.GET("/ping", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})
	return r
}

func postJSON(t *testing.T, r *gin.Engine, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	return w
}

func TestValidateBodyAcceptsValidRegisterRequest(t *testing.T) {
	body := `{"stellar_address":"` + validStellarAddress + `","email":"a@example.com","username":"alice","password":"correct-horse"}`
	w := postJSON(t, validationRouter(), "/auth/register", body)
	assert.Equal(t, http.StatusCreated, w.Code, w.Body.String())
}

func TestValidateBodyRejectsMissingAndInvalidFields(t *testing.T) {
	// Missing password, malformed email, bad-checksum Stellar address.
	body := `{"stellar_address":"GCNIPSNVY5VAEAP3YNQWF7ZARHP5FZRE33XJO5CV7RET7XCZX3JGVUPA","email":"not-an-email","username":"al"}`
	w := postJSON(t, validationRouter(), "/auth/register", body)
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	for _, want := range []string{`"code":"validation_failed"`, `"field":"stellar_address"`, `"field":"email"`, `"field":"username"`, `"field":"password"`, "password is required"} {
		assert.Contains(t, w.Body.String(), want)
	}
}

func TestValidateBodyRejectsWrongTypeAndEmptyBody(t *testing.T) {
	r := validationRouter()
	w := postJSON(t, r, "/auth/register", `{"email":123,"password":"correct-horse"}`)
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"field":"email"`)
	w = postJSON(t, r, "/auth/register", ``)
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
}

func TestValidateRequestBodyRejectsMalformedAndScalarJSON(t *testing.T) {
	r := validationRouter()
	for _, body := range []string{`{"email":`, `null`, `"hello"`, `42`} {
		w := postJSON(t, r, "/action", body)
		assert.Equal(t, http.StatusBadRequest, w.Code, "body %s: %s", body, w.Body.String())
	}
}

func TestValidateRequestBodyAllowsEmptyBodyAndGET(t *testing.T) {
	r := validationRouter()
	w := postJSON(t, r, "/action", ``)
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ping", nil))
	assert.Equal(t, http.StatusOK, w.Code)
}

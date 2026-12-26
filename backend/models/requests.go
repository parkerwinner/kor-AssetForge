package models

// Shared API request bodies with validation tags. Both the gin "binding"
// tag and the go-playground "validate" tag are set (identically) so the
// structs validate the same way whether a handler binds them with
// ShouldBindJSON or the validation middleware checks them first.
//
// Field names and constraints mirror the existing auth handler request
// structs; RegisterRequest additionally requires a checksum-valid Stellar
// address, which previously reached the database unchecked.

// RegisterRequest is the body of POST /auth/register.
type RegisterRequest struct {
	StellarAddress string `json:"stellar_address" binding:"required,stellar_address" validate:"required,stellar_address"`
	Email          string `json:"email" binding:"required,email" validate:"required,email"`
	Username       string `json:"username" binding:"required,min=3,max=50" validate:"required,min=3,max=50"`
	Password       string `json:"password" binding:"required,min=8" validate:"required,min=8"`
}

// LoginRequest is the body of POST /auth/login.
type LoginRequest struct {
	Email    string `json:"email" binding:"required,email" validate:"required,email"`
	Password string `json:"password" binding:"required" validate:"required"`
}

// RefreshTokenRequest is the body of POST /auth/refresh.
type RefreshTokenRequest struct {
	RefreshToken string `json:"refresh_token" binding:"required" validate:"required"`
}

// VerifyEmailRequest is the body of POST /auth/verify-email.
type VerifyEmailRequest struct {
	Token string `json:"token" binding:"required" validate:"required"`
}

// ForgotPasswordRequest is the body of POST /auth/forgot-password.
type ForgotPasswordRequest struct {
	Email string `json:"email" binding:"required,email" validate:"required,email"`
}

// ResetPasswordRequest is the body of POST /auth/reset-password.
type ResetPasswordRequest struct {
	Token    string `json:"token" binding:"required" validate:"required"`
	Password string `json:"password" binding:"required,min=8" validate:"required,min=8"`
}

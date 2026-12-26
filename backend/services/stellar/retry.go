package stellar

// Retry and circuit-breaker logic for Horizon API calls (#475).
//
// RetryTransport is an http.RoundTripper installed on the Horizon client's
// http.Client, so every horizonclient call (AccountDetail, SubmitTransaction,
// ...) gets the same policy without changes at call sites:
//
//   - 5xx responses (except 501) and network errors/timeouts are retried with
//     exponential backoff (1s, 2s, 4s by default). A Retry-After header on a
//     retryable 5xx (e.g. 503) raises that wait, capped at MaxBackoff.
//   - 4xx responses are returned immediately; they are permanent client errors.
//   - A circuit breaker opens after BreakerThreshold consecutive failed
//     attempts and rejects requests until BreakerCooldown elapses, so an
//     unavailable Horizon does not cause a retry storm.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/cenkalti/backoff/v5"
	"go.uber.org/zap"

	"github.com/parkerwinner/kor-AssetForge/metrics"
)

// Default Horizon retry policy.
const (
	DefaultHorizonMaxRetries       = 3
	DefaultHorizonInitialBackoff   = time.Second
	DefaultHorizonMaxBackoff       = 30 * time.Second
	DefaultHorizonRequestTimeout   = 10 * time.Second
	DefaultHorizonBreakerThreshold = 5
	DefaultHorizonBreakerCooldown  = 30 * time.Second
)

const (
	reasonServerError  = "server_error"
	reasonNetworkError = "network_error"
)

// ErrCircuitOpen is returned when the Horizon circuit breaker rejects a request.
var ErrCircuitOpen = errors.New("stellar: horizon circuit breaker is open")

// RetryConfig controls retry and circuit-breaker behaviour for Horizon calls.
type RetryConfig struct {
	// MaxRetries is the number of retries after the first attempt. 0 disables retries.
	MaxRetries int
	// InitialBackoff is the delay before the first retry; it doubles each retry.
	InitialBackoff time.Duration
	// MaxBackoff caps a single backoff delay.
	MaxBackoff time.Duration
	// RequestTimeout bounds how long one attempt waits for response headers.
	RequestTimeout time.Duration
	// BreakerThreshold is the number of consecutive failed attempts that opens the breaker.
	BreakerThreshold int
	// BreakerCooldown is how long the breaker stays open before allowing a probe.
	BreakerCooldown time.Duration
}

// DefaultRetryConfig returns the documented default policy.
func DefaultRetryConfig() RetryConfig {
	return RetryConfig{
		MaxRetries:       DefaultHorizonMaxRetries,
		InitialBackoff:   DefaultHorizonInitialBackoff,
		MaxBackoff:       DefaultHorizonMaxBackoff,
		RequestTimeout:   DefaultHorizonRequestTimeout,
		BreakerThreshold: DefaultHorizonBreakerThreshold,
		BreakerCooldown:  DefaultHorizonBreakerCooldown,
	}
}

// withDefaults fills zero or invalid fields from DefaultRetryConfig.
func (c RetryConfig) withDefaults() RetryConfig {
	d := DefaultRetryConfig()
	if c.MaxRetries < 0 {
		c.MaxRetries = d.MaxRetries
	}
	if c.InitialBackoff <= 0 {
		c.InitialBackoff = d.InitialBackoff
	}
	if c.MaxBackoff <= 0 {
		c.MaxBackoff = d.MaxBackoff
	}
	if c.RequestTimeout <= 0 {
		c.RequestTimeout = d.RequestTimeout
	}
	if c.BreakerThreshold <= 0 {
		c.BreakerThreshold = d.BreakerThreshold
	}
	if c.BreakerCooldown <= 0 {
		c.BreakerCooldown = d.BreakerCooldown
	}
	return c
}

// newBackOff builds a deterministic exponential backoff (no jitter) so the
// schedule is exactly InitialBackoff, 2x, 4x, ... capped at MaxBackoff.
func (c RetryConfig) newBackOff() backoff.BackOff {
	return &backoff.ExponentialBackOff{
		InitialInterval:     c.InitialBackoff,
		RandomizationFactor: 0,
		Multiplier:          2,
		MaxInterval:         c.MaxBackoff,
	}
}

// retryAfterBackOff wraps the exponential schedule so a Retry-After header
// on a retryable 5xx can raise the next wait (never lower it), capped at
// MaxBackoff. 429 stays unretried by design; this only applies to 5xx.
type retryAfterBackOff struct {
	inner   backoff.BackOff
	max     time.Duration
	mu      sync.Mutex
	pending time.Duration
}

func (b *retryAfterBackOff) set(d time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if d > b.pending {
		b.pending = d
	}
}

func (b *retryAfterBackOff) NextBackOff() time.Duration {
	d := b.inner.NextBackOff()
	b.mu.Lock()
	if b.pending > d {
		d = b.pending
	}
	b.pending = 0
	b.mu.Unlock()
	if b.max > 0 && d > b.max {
		d = b.max
	}
	return d
}

func (b *retryAfterBackOff) Reset() {
	b.inner.Reset()
	b.mu.Lock()
	b.pending = 0
	b.mu.Unlock()
}

// parseRetryAfter reads a Retry-After header (delta-seconds or HTTP-date).
func parseRetryAfter(resp *http.Response, now time.Time) (time.Duration, bool) {
	if resp == nil {
		return 0, false
	}
	v := strings.TrimSpace(resp.Header.Get("Retry-After"))
	if v == "" {
		return 0, false
	}
	if secs, err := strconv.Atoi(v); err == nil {
		if secs < 0 {
			return 0, false
		}
		return time.Duration(secs) * time.Second, true
	}
	if when, err := http.ParseTime(v); err == nil {
		if d := when.Sub(now); d > 0 {
			return d, true
		}
		return 0, true
	}
	return 0, false
}

// ============================================================
// Circuit breaker
// ============================================================

// CircuitState is the state of a CircuitBreaker.
type CircuitState int

const (
	CircuitClosed CircuitState = iota
	CircuitHalfOpen
	CircuitOpen
)

func (s CircuitState) String() string {
	switch s {
	case CircuitClosed:
		return "closed"
	case CircuitHalfOpen:
		return "half_open"
	case CircuitOpen:
		return "open"
	default:
		return "unknown"
	}
}

// CircuitBreaker trips after a run of consecutive failures and lets a single
// probe through once the cooldown has elapsed.
type CircuitBreaker struct {
	mu            sync.Mutex
	state         CircuitState
	failures      int
	threshold     int
	cooldown      time.Duration
	openedAt      time.Time
	probeInFlight bool
	now           func() time.Time
	onChange      func(CircuitState)
}

// NewCircuitBreaker creates a closed breaker. onChange may be nil.
func NewCircuitBreaker(threshold int, cooldown time.Duration, onChange func(CircuitState)) *CircuitBreaker {
	return &CircuitBreaker{
		threshold: threshold,
		cooldown:  cooldown,
		now:       time.Now,
		onChange:  onChange,
	}
}

// State returns the current state.
func (b *CircuitBreaker) State() CircuitState {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state
}

// Allow reports whether a request may be attempted.
func (b *CircuitBreaker) Allow() bool {
	b.mu.Lock()
	defer b.mu.Unlock()

	switch b.state {
	case CircuitOpen:
		if b.now().Sub(b.openedAt) < b.cooldown {
			return false
		}
		b.setState(CircuitHalfOpen)
		b.probeInFlight = true
		return true
	case CircuitHalfOpen:
		if b.probeInFlight {
			return false
		}
		b.probeInFlight = true
		return true
	default:
		return true
	}
}

// Success records an attempt that reached a healthy Horizon (2xx-4xx).
func (b *CircuitBreaker) Success() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.failures = 0
	b.probeInFlight = false
	if b.state != CircuitClosed {
		b.setState(CircuitClosed)
	}
}

// Failure records an attempt that failed with a 5xx or network error.
func (b *CircuitBreaker) Failure() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.probeInFlight = false
	b.failures++
	if b.state == CircuitHalfOpen || (b.state == CircuitClosed && b.failures >= b.threshold) {
		b.openedAt = b.now()
		b.setState(CircuitOpen)
	}
}

// Release frees a half-open probe slot without judging Horizon's health, e.g.
// when the caller canceled the request.
func (b *CircuitBreaker) Release() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.probeInFlight = false
}

func (b *CircuitBreaker) setState(s CircuitState) {
	b.state = s
	if s == CircuitClosed {
		b.failures = 0
	}
	if b.onChange != nil {
		b.onChange(s)
	}
}

// ============================================================
// Retry transport
// ============================================================

// retryableStatusError carries a retryable 5xx response through backoff.Retry
// so the last response can be returned to the caller unchanged.
type retryableStatusError struct {
	resp *http.Response
}

func (e *retryableStatusError) Error() string {
	return fmt.Sprintf("horizon returned %s", e.resp.Status)
}

// RetryTransport wraps an http.RoundTripper with retry and circuit breaking.
type RetryTransport struct {
	base    http.RoundTripper
	cfg     RetryConfig
	breaker *CircuitBreaker
	logger  *zap.Logger
}

// NewRetryTransport wraps base (http.DefaultTransport when nil).
func NewRetryTransport(base http.RoundTripper, cfg RetryConfig, logger *zap.Logger) *RetryTransport {
	if base == nil {
		base = http.DefaultTransport
	}
	if logger == nil {
		logger = zap.NewNop()
	}
	cfg = cfg.withDefaults()
	breaker := NewCircuitBreaker(cfg.BreakerThreshold, cfg.BreakerCooldown, func(s CircuitState) {
		metrics.SetHorizonCircuitState(int(s), s.String())
		logger.Warn("horizon circuit breaker state changed", zap.String("state", s.String()))
	})
	return &RetryTransport{base: base, cfg: cfg, breaker: breaker, logger: logger}
}

// Breaker exposes the transport's circuit breaker (for health checks and tests).
func (t *RetryTransport) Breaker() *CircuitBreaker {
	return t.breaker
}

// RoundTrip implements http.RoundTripper.
func (t *RetryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	maxTries := uint(t.cfg.MaxRetries + 1)
	// A request body that cannot be replayed can only be sent once.
	if req.Body != nil && req.Body != http.NoBody && req.GetBody == nil {
		maxTries = 1
	}

	attempt := 0
	var lastReason string
	bo := &retryAfterBackOff{inner: t.cfg.newBackOff(), max: t.cfg.MaxBackoff}

	operation := func() (*http.Response, error) {
		attempt++
		if !t.breaker.Allow() {
			return nil, backoff.Permanent(ErrCircuitOpen)
		}

		attemptReq := req
		if attempt > 1 && req.GetBody != nil {
			body, err := req.GetBody()
			if err != nil {
				t.breaker.Release()
				return nil, backoff.Permanent(err)
			}
			attemptReq = req.Clone(ctx)
			attemptReq.Body = body
		}

		resp, err := t.base.RoundTrip(attemptReq)
		if err != nil {
			if ctx.Err() == nil && isRetryableNetworkError(err) {
				t.breaker.Failure()
				lastReason = reasonNetworkError
				return nil, err
			}
			t.breaker.Release()
			return nil, backoff.Permanent(err)
		}

		if isRetryableStatus(resp.StatusCode) {
			t.breaker.Failure()
			lastReason = reasonServerError
			if wait, ok := parseRetryAfter(resp, time.Now()); ok {
				bo.set(wait)
			}
			return resp, &retryableStatusError{resp: resp}
		}

		t.breaker.Success()
		return resp, nil
	}

	notify := func(err error, wait time.Duration) {
		var statusErr *retryableStatusError
		if errors.As(err, &statusErr) {
			// Discard the failed response before retrying so the connection is reused.
			_, _ = io.Copy(io.Discard, statusErr.resp.Body)
			_ = statusErr.resp.Body.Close()
		}
		metrics.RecordHorizonRetry(lastReason)
		t.logger.Warn("retrying horizon request",
			zap.String("method", req.Method),
			zap.String("host", req.URL.Host),
			zap.String("path", req.URL.Path),
			zap.Int("attempt", attempt),
			zap.Uint("max_attempts", maxTries),
			zap.String("reason", lastReason),
			zap.Duration("backoff", wait),
			zap.Error(err),
		)
	}

	resp, err := backoff.Retry(ctx, operation,
		backoff.WithBackOff(bo),
		backoff.WithMaxTries(maxTries),
		backoff.WithMaxElapsedTime(0),
		backoff.WithNotify(notify),
	)

	var statusErr *retryableStatusError
	switch {
	case err == nil:
		metrics.RecordHorizonRequest(outcomeForStatus(resp.StatusCode))
		return resp, nil
	case errors.As(err, &statusErr):
		// Out of retries on a 5xx: hand the response to horizonclient so it can
		// decode the Horizon problem document as usual.
		t.exhausted(req, attempt, reasonServerError, err)
		metrics.RecordHorizonRequest("server_error")
		return statusErr.resp, nil
	}

	if resp != nil {
		_ = resp.Body.Close()
	}
	switch {
	case errors.Is(err, ErrCircuitOpen):
		metrics.RecordHorizonRequest("circuit_open")
	case ctx.Err() != nil:
		metrics.RecordHorizonRequest("canceled")
	default:
		if lastReason == reasonNetworkError {
			t.exhausted(req, attempt, reasonNetworkError, err)
		}
		metrics.RecordHorizonRequest("network_error")
	}
	return nil, err
}

func (t *RetryTransport) exhausted(req *http.Request, attempts int, reason string, err error) {
	if attempts <= 1 {
		return
	}
	metrics.RecordHorizonRetriesExhausted(reason)
	t.logger.Error("horizon request failed after retries",
		zap.String("method", req.Method),
		zap.String("host", req.URL.Host),
		zap.String("path", req.URL.Path),
		zap.Int("attempts", attempts),
		zap.String("reason", reason),
		zap.Error(err),
	)
}

// isRetryableStatus reports whether an HTTP status is a transient server error.
// 4xx responses are client errors and never retried; 501 is permanent.
func isRetryableStatus(code int) bool {
	return code >= 500 && code != http.StatusNotImplemented
}

// isRetryableNetworkError reports whether err is a transient transport failure.
func isRetryableNetworkError(err error) bool {
	if errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.EPIPE) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	var opErr *net.OpError
	return errors.As(err, &opErr)
}

func outcomeForStatus(code int) string {
	switch {
	case code >= 500:
		return "server_error"
	case code >= 400:
		return "client_error"
	default:
		return "success"
	}
}

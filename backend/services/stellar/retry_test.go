package stellar

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stellar/go/clients/horizonclient"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func fastConfig() RetryConfig {
	return RetryConfig{
		MaxRetries:       3,
		InitialBackoff:   10 * time.Millisecond,
		MaxBackoff:       time.Second,
		RequestTimeout:   200 * time.Millisecond,
		BreakerThreshold: 100,
		BreakerCooldown:  time.Minute,
	}
}

func newTestClient(cfg RetryConfig) (*http.Client, *RetryTransport) {
	transport := NewRetryTransport(newHorizonBaseTransport(cfg.withDefaults()), cfg, nil)
	return &http.Client{Transport: transport}, transport
}

func TestDefaultBackoffScheduleIs1s2s4s(t *testing.T) {
	b := DefaultRetryConfig().newBackOff()
	assert.Equal(t, time.Second, b.NextBackOff())
	assert.Equal(t, 2*time.Second, b.NextBackOff())
	assert.Equal(t, 4*time.Second, b.NextBackOff())
}

func TestRetriesServerErrorsThenSucceeds(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&calls, 1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	client, _ := newTestClient(fastConfig())
	resp, err := client.Get(srv.URL)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.EqualValues(t, 3, atomic.LoadInt32(&calls))
}

func TestStopsAfterMaxRetriesAndReturnsLastResponse(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("bad gateway"))
	}))
	defer srv.Close()

	client, _ := newTestClient(fastConfig())
	resp, err := client.Get(srv.URL)
	require.NoError(t, err)
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	assert.Equal(t, http.StatusBadGateway, resp.StatusCode)
	assert.Equal(t, "bad gateway", string(body))
	assert.EqualValues(t, 4, atomic.LoadInt32(&calls), "1 attempt + 3 retries")
}

func TestDoesNotRetryClientErrors(t *testing.T) {
	for _, code := range []int{http.StatusBadRequest, http.StatusNotFound, http.StatusTooManyRequests} {
		var calls int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&calls, 1)
			w.WriteHeader(code)
		}))

		client, _ := newTestClient(fastConfig())
		resp, err := client.Get(srv.URL)
		require.NoError(t, err)
		resp.Body.Close()
		srv.Close()

		assert.Equal(t, code, resp.StatusCode)
		assert.EqualValues(t, 1, atomic.LoadInt32(&calls), "status %d must not be retried", code)
	}
}

func TestRetriesTimeouts(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&calls, 1) == 1 {
			time.Sleep(500 * time.Millisecond) // exceeds RequestTimeout
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	client, _ := newTestClient(fastConfig())
	resp, err := client.Get(srv.URL)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.EqualValues(t, 2, atomic.LoadInt32(&calls))
}

func TestRetriesConnectionRefused(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close() // nothing listening any more

	cfg := fastConfig()
	cfg.MaxRetries = 2
	client, transport := newTestClient(cfg)
	_, err := client.Get(url)
	require.Error(t, err)
	assert.False(t, errors.Is(err, ErrCircuitOpen))
	assert.Equal(t, CircuitClosed, transport.Breaker().State())
}

func TestReplaysRequestBodyOnRetry(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		assert.Equal(t, "tx=AAAA", string(body))
		if atomic.AddInt32(&calls, 1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client, _ := newTestClient(fastConfig())
	resp, err := client.Post(srv.URL, "application/x-www-form-urlencoded", strings.NewReader("tx=AAAA"))
	require.NoError(t, err)
	resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.EqualValues(t, 2, atomic.LoadInt32(&calls))
}

func TestRespectsCallerCancellation(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	cfg := fastConfig()
	cfg.InitialBackoff = time.Second
	client, _ := newTestClient(cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)

	start := time.Now()
	_, err := client.Do(req)
	require.Error(t, err)
	assert.Less(t, time.Since(start), 900*time.Millisecond, "must not wait out the full backoff")
	assert.EqualValues(t, 1, atomic.LoadInt32(&calls))
}

func TestCircuitBreakerStopsRetryStorm(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	cfg := fastConfig()
	cfg.BreakerThreshold = 2
	client, transport := newTestClient(cfg)

	_, err := client.Get(srv.URL)
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrCircuitOpen))
	assert.EqualValues(t, 2, atomic.LoadInt32(&calls), "breaker must cut retries short")
	assert.Equal(t, CircuitOpen, transport.Breaker().State())

	_, err = client.Get(srv.URL)
	assert.True(t, errors.Is(err, ErrCircuitOpen))
	assert.EqualValues(t, 2, atomic.LoadInt32(&calls), "open breaker must not reach Horizon")
}

func TestCircuitBreakerHalfOpenRecovery(t *testing.T) {
	now := time.Unix(0, 0)
	b := NewCircuitBreaker(1, 10*time.Second, nil)
	b.now = func() time.Time { return now }

	require.True(t, b.Allow())
	b.Failure()
	assert.Equal(t, CircuitOpen, b.State())
	assert.False(t, b.Allow())

	now = now.Add(11 * time.Second)
	assert.True(t, b.Allow(), "probe allowed after cooldown")
	assert.Equal(t, CircuitHalfOpen, b.State())
	assert.False(t, b.Allow(), "only one probe at a time")

	b.Success()
	assert.Equal(t, CircuitClosed, b.State())
	assert.True(t, b.Allow())

	b.Failure()
	now = now.Add(11 * time.Second)
	require.True(t, b.Allow())
	b.Failure()
	assert.Equal(t, CircuitOpen, b.State(), "failed probe re-opens the breaker")
}

func TestHorizonClientUsesRetryTransport(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&calls, 1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/hal+json")
		_, _ = w.Write([]byte(`{"id":"GABC","account_id":"GABC","sequence":"1","balances":[]}`))
	}))
	defer srv.Close()

	client := NewHorizonClient(srv.URL, fastConfig(), nil)
	account, err := client.AccountDetail(horizonclient.AccountRequest{AccountID: "GABC"})
	require.NoError(t, err)
	assert.Equal(t, "GABC", account.AccountID)
	assert.EqualValues(t, 2, atomic.LoadInt32(&calls))
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		header string
		want   time.Duration
		ok     bool
	}{
		{"", 0, false},
		{"2", 2 * time.Second, true},
		{"0", 0, true},
		{"-1", 0, false},
		{"garbage", 0, false},
		{now.Add(3 * time.Second).Format(http.TimeFormat), 3 * time.Second, true},
		{now.Add(-time.Minute).Format(http.TimeFormat), 0, true},
	}
	for _, tc := range cases {
		resp := &http.Response{Header: http.Header{}}
		if tc.header != "" {
			resp.Header.Set("Retry-After", tc.header)
		}
		got, ok := parseRetryAfter(resp, now)
		assert.Equal(t, tc.ok, ok, "header %q", tc.header)
		assert.Equal(t, tc.want, got, "header %q", tc.header)
	}
	_, ok := parseRetryAfter(nil, now)
	assert.False(t, ok)
}

func TestRetryAfterBackOffRaisesWaitAndCaps(t *testing.T) {
	cfg := fastConfig()
	cfg.MaxBackoff = 5 * time.Second
	bo := &retryAfterBackOff{inner: cfg.newBackOff(), max: cfg.MaxBackoff}

	// No header: plain exponential schedule.
	assert.Equal(t, cfg.InitialBackoff, bo.NextBackOff())

	// Retry-After raises (never lowers) the next wait, then is consumed.
	bo.set(2 * time.Second)
	assert.Equal(t, 2*time.Second, bo.NextBackOff())
	assert.Less(t, bo.NextBackOff(), 2*time.Second)

	// Capped at MaxBackoff.
	bo.set(time.Hour)
	assert.Equal(t, cfg.MaxBackoff, bo.NextBackOff())
}

func TestRetryAfterOn503IsHonoured(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	cfg := fastConfig() // 10ms initial backoff: only Retry-After explains >=900ms
	client, _ := newTestClient(cfg)
	start := time.Now()
	resp, err := client.Get(srv.URL)
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, int32(2), calls.Load())
	assert.GreaterOrEqual(t, time.Since(start), 900*time.Millisecond)
}

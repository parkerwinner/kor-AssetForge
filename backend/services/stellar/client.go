package stellar

import (
	"net"
	"net/http"
	"time"

	"github.com/stellar/go/clients/horizonclient"
	"go.uber.org/zap"
)

// NewHorizonClient returns a Horizon client whose HTTP calls go through
// RetryTransport, giving every horizonclient method exponential-backoff
// retries and circuit breaking (#475).
func NewHorizonClient(horizonURL string, cfg RetryConfig, logger *zap.Logger) *horizonclient.Client {
	cfg = cfg.withDefaults()
	if horizonURL == "" {
		// Preserve the previous public-testnet default for direct callers;
		// config.InitStellarClient passes the utils client's URL through.
		horizonURL = horizonclient.DefaultTestNetClient.HorizonURL
	}
	return &horizonclient.Client{
		HorizonURL: horizonURL,
		HTTP: &http.Client{
			Transport: NewRetryTransport(newHorizonBaseTransport(cfg), cfg, logger),
		},
	}
}

// newHorizonBaseTransport bounds each attempt so a hung Horizon surfaces as a
// retryable timeout instead of consuming the caller's whole deadline.
func newHorizonBaseTransport(cfg RetryConfig) *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{
		Timeout:   5 * time.Second,
		KeepAlive: 30 * time.Second,
	}).DialContext
	transport.TLSHandshakeTimeout = 5 * time.Second
	transport.ResponseHeaderTimeout = cfg.RequestTimeout
	return transport
}

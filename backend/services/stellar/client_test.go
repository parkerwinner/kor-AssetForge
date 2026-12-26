package stellar

import (
	"net/http"
	"testing"

	"github.com/stellar/go/clients/horizonclient"
)

func TestNewHorizonClientDefaultsAndRetryTransport(t *testing.T) {
	client := NewHorizonClient("", DefaultRetryConfig(), nil)
	if client.HorizonURL != horizonclient.DefaultTestNetClient.HorizonURL {
		t.Fatalf("HorizonURL = %q, want testnet default %q", client.HorizonURL, horizonclient.DefaultTestNetClient.HorizonURL)
	}
	httpClient, ok := client.HTTP.(*http.Client)
	if !ok {
		t.Fatalf("HTTP = %T, want *http.Client", client.HTTP)
	}
	if _, ok := httpClient.Transport.(*RetryTransport); !ok {
		t.Fatalf("Transport = %T, want *RetryTransport", httpClient.Transport)
	}

	custom := NewHorizonClient("https://horizon.example.org/", DefaultRetryConfig(), nil)
	if custom.HorizonURL != "https://horizon.example.org/" {
		t.Fatalf("custom HorizonURL = %q, want preserved", custom.HorizonURL)
	}
}

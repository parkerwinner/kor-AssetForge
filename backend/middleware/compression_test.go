package middleware

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/parkerwinner/kor-AssetForge/config"
)

// largeAssetListJSON builds a representative list-endpoint payload: 100 asset
// records with the field mix the API returns (ids, names, amounts, statuses).
func largeAssetListJSON() []byte {
	type asset struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		Symbol      string `json:"symbol"`
		Issuer      string `json:"issuer"`
		TotalSupply string `json:"total_supply"`
		PriceUSD    string `json:"price_usd"`
		Status      string `json:"status"`
		CreatedAt   string `json:"created_at"`
	}
	assets := make([]asset, 100)
	for i := range assets {
		assets[i] = asset{
			ID:          fmt.Sprintf("asset-%04d", i),
			Name:        fmt.Sprintf("Tokenized Real Estate Property %d", i),
			Symbol:      fmt.Sprintf("PROP%d", i),
			Issuer:      "GABCDEF1234567890ABCDEFGHIJKLMNOPQRSTUVWXYZ1234567890ABCD",
			TotalSupply: "1000000.0000000",
			PriceUSD:    "125.50",
			Status:      "active",
			CreatedAt:   "2026-12-01T10:00:00Z",
		}
	}
	payload, err := json.Marshal(map[string]any{
		"data": assets,
		"pagination": map[string]any{
			"page": 1, "limit": 100, "total": 100, "total_pages": 1,
		},
	})
	if err != nil {
		panic(err)
	}
	return payload
}

// defaultCompressionConfig mirrors config.LoadCompressionConfig defaults
// (enabled, level 5, 1 KiB) without depending on the process environment.
func defaultCompressionConfig() config.CompressionConfig {
	return config.CompressionConfig{Enabled: true, Level: 5, MinSize: 1024}
}

func compressionTestRouter(cfg config.CompressionConfig, handler gin.HandlerFunc) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(GzipCompression(cfg))
	r.GET("/assets", handler)
	return r
}

func jsonHandler(payload []byte) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Data(http.StatusOK, "application/json; charset=utf-8", payload)
	}
}

func doRequest(r *gin.Engine, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/assets", nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func gunzip(t *testing.T, body []byte) []byte {
	t.Helper()
	reader, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("response claims gzip but does not decode: %v", err)
	}
	defer reader.Close()
	decoded, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("gzip body corrupt: %v", err)
	}
	return decoded
}

func TestCompressionLargeJSON(t *testing.T) {
	payload := largeAssetListJSON()
	r := compressionTestRouter(defaultCompressionConfig(), jsonHandler(payload))
	rec := doRequest(r, map[string]string{"Accept-Encoding": "gzip"})

	if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	if vary := rec.Header().Get("Vary"); !strings.Contains(vary, "Accept-Encoding") {
		t.Fatalf("Vary = %q, want it to contain Accept-Encoding", vary)
	}
	if cl := rec.Header().Get("Content-Length"); cl != "" {
		t.Fatalf("Content-Length = %q, want removed for compressed response", cl)
	}
	decoded := gunzip(t, rec.Body.Bytes())
	if !bytes.Equal(decoded, payload) {
		t.Fatal("decompressed body does not match original payload")
	}
	reduction := 100 * (1 - float64(rec.Body.Len())/float64(len(payload)))
	t.Logf("large JSON: %d bytes -> %d bytes gzip (%.1f%% smaller)",
		len(payload), rec.Body.Len(), reduction)
	if reduction < 70 {
		t.Fatalf("size reduction %.1f%%, want > 70%% for large JSON", reduction)
	}
}

func TestCompressionSkipsWithoutAcceptEncoding(t *testing.T) {
	payload := largeAssetListJSON()
	r := compressionTestRouter(defaultCompressionConfig(), jsonHandler(payload))
	rec := doRequest(r, nil)

	if got := rec.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("Content-Encoding = %q, want none without Accept-Encoding", got)
	}
	if !bytes.Equal(rec.Body.Bytes(), payload) {
		t.Fatal("plain body was modified")
	}
	if vary := rec.Header().Get("Vary"); !strings.Contains(vary, "Accept-Encoding") {
		t.Fatalf("Vary = %q, want Accept-Encoding even for plain variant", vary)
	}
}

func TestCompressionAcceptEncodingQValues(t *testing.T) {
	payload := largeAssetListJSON()
	cases := []struct {
		header string
		want   string
	}{
		{"gzip", "gzip"},
		{"br, gzip", "gzip"},
		{"gzip;q=0", ""},
		{"gzip;q=0, *;q=1", ""},
		{"*", "gzip"},
		{"br", ""},
		{"identity", ""},
	}
	for _, tc := range cases {
		r := compressionTestRouter(defaultCompressionConfig(), jsonHandler(payload))
		rec := doRequest(r, map[string]string{"Accept-Encoding": tc.header})
		if got := rec.Header().Get("Content-Encoding"); got != tc.want {
			t.Errorf("Accept-Encoding %q: Content-Encoding = %q, want %q", tc.header, got, tc.want)
		}
	}
}

func TestCompressionSkipsSmallBody(t *testing.T) {
	payload := []byte(`{"status":"ok"}`)
	r := compressionTestRouter(defaultCompressionConfig(), jsonHandler(payload))
	rec := doRequest(r, map[string]string{"Accept-Encoding": "gzip"})

	if got := rec.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("Content-Encoding = %q, want none below min size", got)
	}
	if !bytes.Equal(rec.Body.Bytes(), payload) {
		t.Fatal("small body was modified")
	}
}

func TestCompressionSkipsAlreadyCompressedTypes(t *testing.T) {
	payload := bytes.Repeat([]byte{0x89, 'P', 'N', 'G'}, 4096)
	handler := func(c *gin.Context) {
		c.Data(http.StatusOK, "image/png", payload)
	}
	r := compressionTestRouter(defaultCompressionConfig(), handler)
	rec := doRequest(r, map[string]string{"Accept-Encoding": "gzip"})

	if got := rec.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("Content-Encoding = %q, want none for image/png", got)
	}
	if !bytes.Equal(rec.Body.Bytes(), payload) {
		t.Fatal("image body was modified")
	}
}

func TestCompressionSkipsPreEncodedResponse(t *testing.T) {
	payload := largeAssetListJSON()
	handler := func(c *gin.Context) {
		c.Header("Content-Encoding", "br")
		c.Data(http.StatusOK, "application/json", payload)
	}
	r := compressionTestRouter(defaultCompressionConfig(), handler)
	rec := doRequest(r, map[string]string{"Accept-Encoding": "gzip"})

	if got := rec.Header().Get("Content-Encoding"); got != "br" {
		t.Fatalf("Content-Encoding = %q, want untouched br", got)
	}
	if !bytes.Equal(rec.Body.Bytes(), payload) {
		t.Fatal("pre-encoded body was modified")
	}
}

func TestCompressionTextAndChunkedWrites(t *testing.T) {
	payload := largeAssetListJSON()
	handler := func(c *gin.Context) {
		c.Header("Content-Type", "text/plain; charset=utf-8")
		c.Status(http.StatusOK)
		// Many small writes: the middleware must buffer across chunks
		// until the min-size threshold is crossed, then stream.
		for offset := 0; offset < len(payload); offset += 64 {
			end := offset + 64
			if end > len(payload) {
				end = len(payload)
			}
			_, _ = c.Writer.Write(payload[offset:end])
		}
	}
	r := compressionTestRouter(defaultCompressionConfig(), handler)
	rec := doRequest(r, map[string]string{"Accept-Encoding": "gzip"})

	if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip for chunked text", got)
	}
	if decoded := gunzip(t, rec.Body.Bytes()); !bytes.Equal(decoded, payload) {
		t.Fatal("chunked response did not round-trip")
	}
}

func TestCompressionDisabledAndNoContent(t *testing.T) {
	payload := largeAssetListJSON()
	cfg := defaultCompressionConfig()
	cfg.Enabled = false
	r := compressionTestRouter(cfg, jsonHandler(payload))
	rec := doRequest(r, map[string]string{"Accept-Encoding": "gzip"})
	if got := rec.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("disabled: Content-Encoding = %q, want none", got)
	}

	r = compressionTestRouter(defaultCompressionConfig(), func(c *gin.Context) {
		c.Status(http.StatusNoContent)
	})
	rec = doRequest(r, map[string]string{"Accept-Encoding": "gzip"})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if got := rec.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("204: Content-Encoding = %q, want none", got)
	}
}

func TestCompressionWeakensETag(t *testing.T) {
	payload := largeAssetListJSON()
	handler := func(c *gin.Context) {
		c.Header("ETag", `"abc123"`)
		c.Data(http.StatusOK, "application/json", payload)
	}
	r := compressionTestRouter(defaultCompressionConfig(), handler)
	rec := doRequest(r, map[string]string{"Accept-Encoding": "gzip"})

	if got := rec.Header().Get("ETag"); got != `W/"abc123"` {
		t.Fatalf("ETag = %q, want weakened W/\"abc123\"", got)
	}
}

func TestCompressionSkipsWebSocketUpgrade(t *testing.T) {
	payload := largeAssetListJSON()
	r := compressionTestRouter(defaultCompressionConfig(), jsonHandler(payload))
	rec := doRequest(r, map[string]string{
		"Accept-Encoding":   "gzip",
		"Upgrade":           "websocket",
		"Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ==",
	})
	if got := rec.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("Content-Encoding = %q, want none for websocket upgrade", got)
	}
}

func TestLoadCompressionConfigFromEnv(t *testing.T) {
	t.Setenv("COMPRESSION_ENABLED", "false")
	t.Setenv("COMPRESSION_LEVEL", "1")
	t.Setenv("COMPRESSION_MIN_SIZE", "512")
	cfg := config.LoadCompressionConfig()
	if cfg.Enabled || cfg.Level != 1 || cfg.MinSize != 512 {
		t.Fatalf("config = %+v, want disabled/level 1/min 512", cfg)
	}

	t.Setenv("COMPRESSION_ENABLED", "not-a-bool")
	t.Setenv("COMPRESSION_LEVEL", "99")
	t.Setenv("COMPRESSION_MIN_SIZE", "-5")
	cfg = config.LoadCompressionConfig()
	if cfg != defaultCompressionConfig() {
		t.Fatalf("invalid env: config = %+v, want defaults %+v", cfg, defaultCompressionConfig())
	}
}

func BenchmarkCompressionLargeJSON(b *testing.B) {
	payload := largeAssetListJSON()
	r := compressionTestRouter(defaultCompressionConfig(), jsonHandler(payload))
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		rec := doRequest(r, map[string]string{"Accept-Encoding": "gzip"})
		if rec.Header().Get("Content-Encoding") != "gzip" {
			b.Fatal("expected gzip response")
		}
	}
}

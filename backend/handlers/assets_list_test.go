package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/parkerwinner/kor-AssetForge/models"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type assetListResponse struct {
	Limit      int            `json:"limit"`
	Page       int            `json:"page"`
	Total      int64          `json:"total"`
	TotalPages int            `json:"total_pages"`
	HasNext    bool           `json:"has_next"`
	Data       []models.Asset `json:"data"`
}

// seed: 5 assets — 3 real_estate (2 verified), 2 art (1 verified),
// total_supply 100..500 so value:desc order is deterministic.
func setupAssetList(t *testing.T, withRedis bool) (*gin.Engine, *miniredis.Miniredis) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name())
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { sqlDB.Close() })
	require.NoError(t, db.AutoMigrate(&models.Asset{}))
	seed := []models.Asset{
		{Name: "Alpha House", Symbol: "ALP", ContractID: "CALP", AssetType: "real_estate", TotalSupply: 100, OwnerAddress: "G1", Verified: true},
		{Name: "Beta House", Symbol: "BET", ContractID: "CBET", AssetType: "real_estate", TotalSupply: 300, OwnerAddress: "G1", Verified: true},
		{Name: "Gamma House", Symbol: "GAM", ContractID: "CGAM", AssetType: "real_estate", TotalSupply: 200, OwnerAddress: "G1", Verified: false},
		{Name: "Delta Art", Symbol: "DEL", ContractID: "CDEL", AssetType: "art", TotalSupply: 500, OwnerAddress: "G1", Verified: true},
		{Name: "Epsilon Art", Symbol: "EPS", ContractID: "CEPS", AssetType: "art", TotalSupply: 400, OwnerAddress: "G1", Verified: false},
	}
	require.NoError(t, db.Create(&seed).Error)

	var redisClient *redis.Client
	var mr *miniredis.Miniredis
	if withRedis {
		mr = miniredis.RunT(t)
		redisClient = redis.NewClient(&redis.Options{Addr: mr.Addr()})
	}
	h := &AssetHandler{db: db, redisClient: redisClient}
	r := gin.New()
	r.GET("/api/v1/assets", h.ListAssets)
	return r, mr
}

func getAssets(t *testing.T, r *gin.Engine, url string) (int, assetListResponse, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, url, nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	var resp assetListResponse
	if rec.Code == http.StatusOK {
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp), rec.Body.String())
	}
	return rec.Code, resp, rec.Body.String()
}

func symbols(assets []models.Asset) []string {
	out := make([]string, len(assets))
	for i, a := range assets {
		out[i] = a.Symbol
	}
	return out
}

func TestListAssetsDefaultsAndPagination(t *testing.T) {
	r, _ := setupAssetList(t, false)
	code, resp, _ := getAssets(t, r, "/api/v1/assets")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, 1, resp.Page)
	require.Equal(t, 20, resp.Limit) // default per #30
	require.EqualValues(t, 5, resp.Total)
	require.Len(t, resp.Data, 5)

	code, resp, _ = getAssets(t, r, "/api/v1/assets?page=2&limit=2")
	require.Equal(t, http.StatusOK, code)
	require.EqualValues(t, 5, resp.Total)
	require.Equal(t, 3, resp.TotalPages)
	require.True(t, resp.HasNext)
	require.Equal(t, []string{"GAM", "DEL"}, symbols(resp.Data))
}

func TestListAssetsTypeAndStatusFilters(t *testing.T) {
	r, _ := setupAssetList(t, false)

	code, resp, _ := getAssets(t, r, "/api/v1/assets?type=real_estate")
	require.Equal(t, http.StatusOK, code)
	require.EqualValues(t, 3, resp.Total) // total reflects the filter
	require.Equal(t, []string{"ALP", "BET", "GAM"}, symbols(resp.Data))

	code, resp, _ = getAssets(t, r, "/api/v1/assets?status=active")
	require.Equal(t, http.StatusOK, code)
	require.EqualValues(t, 3, resp.Total)
	require.Equal(t, []string{"ALP", "BET", "DEL"}, symbols(resp.Data))

	code, resp, _ = getAssets(t, r, "/api/v1/assets?type=art&status=inactive")
	require.Equal(t, http.StatusOK, code)
	require.EqualValues(t, 1, resp.Total)
	require.Equal(t, []string{"EPS"}, symbols(resp.Data))

	// Empty result: 200 with empty array (not null), total 0.
	code, resp, body := getAssets(t, r, "/api/v1/assets?type=commodity")
	require.Equal(t, http.StatusOK, code)
	require.EqualValues(t, 0, resp.Total)
	require.Contains(t, body, `"data":[]`)
}

func TestListAssetsSorting(t *testing.T) {
	r, _ := setupAssetList(t, false)

	code, resp, _ := getAssets(t, r, "/api/v1/assets?sort=value:desc")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, []string{"DEL", "EPS", "BET", "GAM", "ALP"}, symbols(resp.Data))

	code, resp, _ = getAssets(t, r, "/api/v1/assets?type=real_estate&sort=value:asc&limit=2&page=2")
	require.Equal(t, http.StatusOK, code)
	require.EqualValues(t, 3, resp.Total)
	require.Equal(t, []string{"BET"}, symbols(resp.Data))

	code, resp, _ = getAssets(t, r, "/api/v1/assets?sort=name:desc&limit=1")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, []string{"GAM"}, symbols(resp.Data))
}

// Negative controls: every invalid parameter must be rejected with 400,
// including injection-shaped sort input (allowlist, never interpolated).
func TestListAssetsRejectsInvalidParams(t *testing.T) {
	r, _ := setupAssetList(t, false)
	for _, url := range []string{
		"/api/v1/assets?page=0",
		"/api/v1/assets?page=-1",
		"/api/v1/assets?page=abc",
		"/api/v1/assets?limit=0",
		"/api/v1/assets?limit=101",
		"/api/v1/assets?limit=-5",
		"/api/v1/assets?status=bogus",
		"/api/v1/assets?sort=password:asc",
		"/api/v1/assets?sort=value:sideways",
		"/api/v1/assets?sort=value:desc%3BDROP%20TABLE%20assets",
		"/api/v1/assets?sort=(CASE%20WHEN%201=1%20THEN%20id%20END):asc",
	} {
		code, _, body := getAssets(t, r, url)
		require.Equal(t, http.StatusBadRequest, code, "%s -> %s", url, body)
	}
	// Table untouched after injection-shaped input.
	code, resp, _ := getAssets(t, r, "/api/v1/assets")
	require.Equal(t, http.StatusOK, code)
	require.EqualValues(t, 5, resp.Total)
}

// Regression for the cache bug: with Redis populated by the default request,
// page 2 / filtered / sorted requests must NOT receive the page-1 payload,
// and invalid params must still 400 instead of serving cache.
func TestListAssetsCacheIsKeyedByParams(t *testing.T) {
	r, mr := setupAssetList(t, true)

	code, resp, _ := getAssets(t, r, "/api/v1/assets?limit=2")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, []string{"ALP", "BET"}, symbols(resp.Data))
	require.NotEmpty(t, mr.Keys())

	code, resp, _ = getAssets(t, r, "/api/v1/assets?limit=2&page=2")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, 2, resp.Page)
	require.Equal(t, []string{"GAM", "DEL"}, symbols(resp.Data))

	code, resp, _ = getAssets(t, r, "/api/v1/assets?type=art")
	require.Equal(t, http.StatusOK, code)
	require.EqualValues(t, 2, resp.Total)
	require.Equal(t, []string{"DEL", "EPS"}, symbols(resp.Data))

	code, resp, _ = getAssets(t, r, "/api/v1/assets?sort=value:desc&limit=1")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, []string{"DEL"}, symbols(resp.Data))

	code, _, _ = getAssets(t, r, "/api/v1/assets?status=bogus")
	require.Equal(t, http.StatusBadRequest, code)

	// Distinct variants cached under distinct keys.
	require.GreaterOrEqual(t, len(mr.Keys()), 4)
}

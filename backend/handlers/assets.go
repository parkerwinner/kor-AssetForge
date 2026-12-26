package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/parkerwinner/kor-AssetForge/apperrors"
	"github.com/parkerwinner/kor-AssetForge/config"
	"github.com/parkerwinner/kor-AssetForge/eventstore"
	"github.com/parkerwinner/kor-AssetForge/middleware"
	"github.com/parkerwinner/kor-AssetForge/models"
	"github.com/parkerwinner/kor-AssetForge/services"
	"github.com/parkerwinner/kor-AssetForge/utils"
	"github.com/parkerwinner/kor-AssetForge/validator"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
)

type contractInvoker interface {
	InvokeContract(contractID, method string, params []interface{}) (string, error)
}

type AssetHandler struct {
	db                   *gorm.DB
	stellarClient        contractInvoker
	assetTokenContractID string
	redisClient          *redis.Client
	emailService         services.EmailService
	workflow             *services.WorkflowService
	metadataService      *services.MetadataService
	transferValidator    *services.TransferValidator
	searchIndex          assetIndexer
}

type assetIndexer interface {
	IndexAsset(ctx context.Context, asset *models.Asset) error
}

// SetSearchIndex makes asset writes keep the search index in sync.
func (h *AssetHandler) SetSearchIndex(index assetIndexer) {
	h.searchIndex = index
}

// indexAsset pushes the asset to the search index in the background; an
// indexing failure must never fail the write that triggered it.
func (h *AssetHandler) indexAsset(asset models.Asset) {
	if h.searchIndex == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := h.searchIndex.IndexAsset(ctx, &asset); err != nil {
			log.Printf("Warning: failed to index asset %d: %v", asset.ID, err)
		}
	}()
}

func NewAssetHandler(db *gorm.DB, stellarClient contractInvoker, redisClient *redis.Client, emailService services.EmailService, contractID string, workflow ...*services.WorkflowService) (*AssetHandler, error) {
	if err := config.ValidateAssetTokenContractID(contractID); err != nil {
		return nil, err
	}
	handler := &AssetHandler{
		db:                   db,
		stellarClient:        stellarClient,
		assetTokenContractID: contractID,
		redisClient:          redisClient,
		emailService:         emailService,
		metadataService:      services.NewMetadataService(db),
		transferValidator:    services.NewTransferValidator(db),
	}
	if len(workflow) > 0 {
		handler.workflow = workflow[0]
	}
	return handler, nil
}

// TokenizeAsset handles formal asset tokenization with Soroban integration
// @Summary Tokenize a new asset
// @Description Create a new fractionalized asset on the Stellar network
// @Tags assets
// @Accept json
// @Produce json
// @Param asset body validator.TokenizeAssetRequest true "Asset creation details"
// @Success 201 {object} models.Asset
// @Failure 400 {object} apperrors.ErrorResponse
// @Failure 500 {object} apperrors.ErrorResponse
// @Router /assets/tokenize [post]
// @Router /assets [post]
func (h *AssetHandler) TokenizeAsset(c *gin.Context) {
	var req validator.TokenizeAssetRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		apperrors.AbortWithError(c, apperrors.Wrap(err, apperrors.CodeBadRequest, "Invalid request payload", http.StatusBadRequest))
		return
	}

	validator.SanitizeStruct(&req)
	req.Symbol = strings.ToUpper(req.Symbol)

	if err := validator.ValidateStruct(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	fractionHandler := NewFractionHandler(h.db)
	assetConfig, _ := fractionHandler.GetApplicableConfig(req.AssetType)
	if assetConfig != nil {
		if req.Fractions > 0 {
			fractionSize := float64(req.TotalSupply) / float64(req.Fractions)
			if fractionSize < assetConfig.MinFractionSize {
				apperrors.AbortWithError(c, apperrors.NewBadRequestError(
					"Fraction size too small: minimum is "+fmt.Sprintf("%f", assetConfig.MinFractionSize)))
				return
			}
			if fractionSize > assetConfig.MaxFractionSize {
				apperrors.AbortWithError(c, apperrors.NewBadRequestError(
					"Fraction size too large: maximum is "+fmt.Sprintf("%f", assetConfig.MaxFractionSize)))
				return
			}
		}
		if assetConfig.RequireAccreditation {
			var user models.User
			if err := h.db.First(&user, c.GetUint("user_id")).Error; err != nil || !user.AccreditedInvestor {
				apperrors.AbortWithError(c, apperrors.NewForbiddenError("Accredited investor status required for this asset type"))
				return
			}
		}
	}

	metadataJSON, _ := json.Marshal(req.Metadata)

	asset := models.Asset{
		Name:         req.Name,
		Symbol:       req.Symbol,
		Description:  req.Description,
		AssetType:    req.AssetType,
		TotalSupply:  req.TotalSupply,
		Fractions:    req.Fractions,
		OwnerAddress: req.IssuerAccount,
		Metadata:     string(metadataJSON),
		Verified:     false,
	}

	store := eventstore.New(h.db)
	err := h.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&asset).Error; err != nil {
			return err
		}
		store = eventstore.New(tx)
		_, err := store.Append(c.Request.Context(), asset.ID, models.AssetCreated, map[string]interface{}{
			"name": asset.Name, "symbol": asset.Symbol, "description": asset.Description,
			"asset_type": asset.AssetType, "owner_address": asset.OwnerAddress,
			"total_supply": asset.TotalSupply,
		}, nil, "")
		return err
	})
	if err != nil {
		apperrors.AbortWithError(c, apperrors.Wrap(err, apperrors.CodeDatabaseError, "Failed to create asset record", http.StatusInternalServerError))
		return
	}
	BroadcastEvent(TopicAssets, EventAssetCreated, gin.H{"assetId": asset.ID})
	c.Set("audit_asset_id", asset.ID)
	middleware.SetAssetAuditState(c, nil, asset)

	h.invalidateAssetListCache()

	params := []interface{}{req.Name, req.Symbol, req.TotalSupply, req.IssuerAccount}
	txHash, err := h.stellarClient.InvokeContract(h.assetTokenContractID, "mint", params)
	if err != nil {
		h.indexAsset(asset)
		c.JSON(http.StatusAccepted, gin.H{
			"message": "Asset created in database but contract invocation failed",
			"asset":   asset,
		})
		return
	}

	h.db.Model(&asset).Update("verified", true)
	asset.Verified = true
	middleware.SetAssetAuditState(c, nil, asset)
	h.indexAsset(asset)

	c.JSON(http.StatusCreated, gin.H{
		"message": "Asset tokenized successfully",
		"asset":   asset,
		"tx_hash": txHash,
	})
}

// assetSortColumns is the allowlist for ?sort=field:direction (#30).
// "value" is the issue's example name; assets have no value column, so it
// maps to total_supply, the closest stored magnitude. Raw client input is
// never interpolated into ORDER BY -- only these constants are.
var assetSortColumns = map[string]string{
	"value":        "total_supply",
	"total_supply": "total_supply",
	"name":         "name",
	"created_at":   "created_at",
	"updated_at":   "updated_at",
	"id":           "id",
}

// parseAssetSort validates "field", "field:asc" or "field:desc" and returns
// a safe ORDER BY clause built only from allowlisted constants.
func parseAssetSort(sortParam string) (string, error) {
	if sortParam == "" {
		return "id asc", nil
	}
	field, direction, hasDirection := strings.Cut(strings.ToLower(strings.TrimSpace(sortParam)), ":")
	column, ok := assetSortColumns[field]
	if !ok {
		return "", fmt.Errorf("invalid sort field %q: allowed fields are value, total_supply, name, created_at, updated_at, id", field)
	}
	if !hasDirection {
		direction = "asc"
	}
	if direction != "asc" && direction != "desc" {
		return "", fmt.Errorf("invalid sort direction %q: use asc or desc", direction)
	}
	// Stable tie-breaker so equal values paginate deterministically.
	return column + " " + direction + ", id asc", nil
}

// assetListCacheKey keys the Redis cache by every parameter that changes the
// result set. Previously a single constant key ("kor:asset:list:page1") was
// served for ANY request once populated, so page 2 / filtered / sorted
// requests silently received the cached default page-1 payload (#30).
func assetListCacheKey(page, limit int, typ, status, sortParam string) string {
	return fmt.Sprintf("kor:asset:list:p=%d:l=%d:type=%s:status=%s:sort=%s",
		page, limit, typ, status, sortParam)
}

// invalidateAssetListCache drops every cached list variant (and the legacy
// constant key) after a write.
func (h *AssetHandler) invalidateAssetListCache() {
	if h.redisClient == nil {
		return
	}
	ctx := context.Background()
	iter := h.redisClient.Scan(ctx, 0, "kor:asset:list:*", 100).Iterator()
	for iter.Next(ctx) {
		if err := h.redisClient.Del(ctx, iter.Val()).Err(); err != nil {
			log.Printf("Warning: failed to invalidate cache %s: %v", iter.Val(), err)
		}
	}
	if err := iter.Err(); err != nil {
		log.Printf("Warning: failed to scan asset list cache: %v", err)
	}
}

// ListAssets returns assets with pagination, type/status filtering and sorting
// @Summary List all assets
// @Description Get a paginated, optionally filtered/sorted list of tokenized assets
// @Tags assets
// @Accept json
// @Produce json
// @Param page query int false "Page number" default(1)
// @Param limit query int false "Page size (max 100)" default(20)
// @Param type query string false "Filter by asset type, e.g. real_estate"
// @Param status query string false "active (verified) or inactive (unverified)"
// @Param sort query string false "field:asc|desc; fields: value,total_supply,name,created_at,updated_at,id"
// @Success 200 {object} utils.Pagination
// @Failure 400 {object} apperrors.ErrorResponse
// @Failure 500 {object} apperrors.ErrorResponse
// @Router /assets [get]
func (h *AssetHandler) ListAssets(c *gin.Context) {
	// Parse and validate FIRST: invalid params must 400 even when a cached
	// payload exists, and the cache key depends on the validated params.
	var query validator.AssetListQuery
	if err := c.ShouldBindQuery(&query); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	// binding:"omitempty,min=1" cannot distinguish absent from explicit 0,
	// and #30 requires 400 for invalid params -- check presence explicitly.
	if _, present := c.GetQuery("page"); present && query.Page < 1 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "page must be >= 1"})
		return
	}
	if _, present := c.GetQuery("limit"); present && query.Limit < 1 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "limit must be >= 1"})
		return
	}
	page := query.Page
	if page == 0 {
		page = 1
	}
	limit := query.Limit
	if limit == 0 {
		limit = 20 // default per #30
	}
	limit = clampPageLimit(limit)
	typ := strings.ToLower(strings.TrimSpace(query.Type))
	status := strings.ToLower(strings.TrimSpace(query.Status))
	sortParam := strings.ToLower(strings.TrimSpace(query.Sort))

	orderBy, err := parseAssetSort(sortParam)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	// Assets have no status column: active == verified (tokenization
	// confirmed on-chain), inactive == not yet verified.
	var verified *bool
	switch status {
	case "":
	case "active", "verified":
		v := true
		verified = &v
	case "inactive", "unverified", "pending":
		v := false
		verified = &v
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid status: use active or inactive"})
		return
	}

	cacheKey := assetListCacheKey(page, limit, typ, status, sortParam)
	if h.redisClient != nil {
		cachedData, err := h.redisClient.Get(c.Request.Context(), cacheKey).Result()
		if err == nil {
			c.Data(http.StatusOK, "application/json", []byte(cachedData))
			return
		} else if err != redis.Nil {
			log.Printf("Redis error on Get %s: %v", cacheKey, err)
		}
	}

	dbQuery := h.db.Model(&models.Asset{})
	if typ != "" {
		dbQuery = dbQuery.Where("asset_type = ?", typ)
	}
	if verified != nil {
		dbQuery = dbQuery.Where("verified = ?", *verified)
	}
	dbQuery = dbQuery.Order(orderBy)

	var assets []models.Asset
	var total int64
	// utils.Paginate counts the filtered query (total reflects filters, not
	// the whole table) and returns data + total/page/limit/total_pages/
	// has_next/has_prev/links -- the existing response shape, kept for
	// backward compatibility.
	paginationRes, err := utils.Paginate(dbQuery, c, page, limit, &total, &assets)
	if err != nil {
		apperrors.AbortWithError(c, apperrors.Wrap(err, apperrors.CodeDatabaseError, "Failed to fetch assets", http.StatusInternalServerError))
		return
	}
	if assets == nil {
		assets = []models.Asset{}
		paginationRes.Data = assets
	}

	if h.redisClient != nil {
		if jsonData, err := json.Marshal(paginationRes); err == nil {
			if err := h.redisClient.Set(c.Request.Context(), cacheKey, jsonData, 5*time.Minute).Err(); err != nil {
				log.Printf("Warning: failed to cache list: %v", err)
			}
		}
	}

	c.JSON(http.StatusOK, paginationRes)
}

// ListTransactions returns all transactions with pagination
// @Summary List transactions
// @Description Get a paginated list of all asset transactions
// @Tags marketplace
// @Accept json
// @Produce json
// @Param page query int false "Page number" default(1)
// @Param limit query int false "Page size" default(20) maximum(100)
// @Param asset_id query int false "Filter by asset ID"
// @Success 200 {object} utils.Pagination
// @Failure 400 {object} apperrors.ErrorResponse
// @Failure 500 {object} apperrors.ErrorResponse
// @Router /transactions [get]
func (h *AssetHandler) ListTransactions(c *gin.Context) {
	var queryParams validator.TransactionQuery
	if err := c.ShouldBindQuery(&queryParams); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	page := queryParams.Page
	if page == 0 {
		page = 1
	}
	if queryParams.Limit == 0 {
		queryParams.Limit = queryParams.PageSize
	}
	limit := clampPageLimit(queryParams.Limit)

	var transactions []models.Transaction
	var total int64
	query := h.db.Model(&models.Transaction{}).Order("created_at desc")
	if queryParams.AssetID != 0 {
		query = query.Where("asset_id = ?", queryParams.AssetID)
	}
	if queryParams.Memo != "" {
		query = query.Where("memo ILIKE ?", "%"+queryParams.Memo+"%")
	}

	paginationRes, err := utils.Paginate(query, c, page, limit, &total, &transactions)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch transactions"})
		return
	}

	c.JSON(http.StatusOK, paginationRes)
}

// ListMarketplaceListings returns marketplace listings with pagination.
// @Summary List marketplace listings
// @Description Get a paginated list of marketplace listings
// @Tags marketplace
// @Produce json
// @Param page query int false "Page number" default(1)
// @Param limit query int false "Page size" default(20) maximum(100)
// @Param active query bool false "Only return active listings" default(true)
// @Success 200 {object} utils.Pagination
// @Router /marketplace/listings [get]
func (h *AssetHandler) ListMarketplaceListings(c *gin.Context) {
	var queryParams validator.PaginationQuery
	if err := c.ShouldBindQuery(&queryParams); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if queryParams.Limit == 0 {
		queryParams.Limit = queryParams.PageSize
	}
	page := queryParams.Page
	if page == 0 {
		page = 1
	}
	limit := clampPageLimit(queryParams.Limit)

	query := h.db.Model(&models.Listing{}).Preload("Asset").Order("created_at DESC", "id DESC")
	if c.DefaultQuery("active", "true") == "true" {
		query = query.Where("active = ?", true)
	}

	var listings []models.Listing
	var total int64
	paginationRes, err := utils.Paginate(query, c, page, limit, &total, &listings)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to fetch marketplace listings"})
		return
	}
	c.JSON(http.StatusOK, paginationRes)
}

// GetAsset returns a specific asset
// @Summary Get asset details
// @Description Get detailed information about a specific asset by its ID
// @Tags assets
// @Accept json
// @Produce json
// @Param id path int true "Asset ID"
// @Success 200 {object} models.Asset
// @Failure 404 {object} apperrors.ErrorResponse
// @Router /assets/{id} [get]
func (h *AssetHandler) GetAsset(c *gin.Context) {
	var uri validator.AssetIDUri
	if err := c.ShouldBindUri(&uri); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid asset ID"})
		return
	}

	cacheKey := fmt.Sprintf("kor:asset:detail:%d", uri.ID)

	// Try fetching from Redis first
	if h.redisClient != nil {
		ctx := context.Background()
		cachedData, err := h.redisClient.Get(ctx, cacheKey).Result()
		if err == nil {
			log.Printf("Cache hit for %s", cacheKey)
			c.Data(http.StatusOK, "application/json", []byte(cachedData))
			return
		} else if err != redis.Nil {
			log.Printf("Redis error on Get %s: %v", cacheKey, err)
		}
	}

	var asset models.Asset
	if err := h.db.First(&asset, uri.ID).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Asset not found"})
		return
	}
	c.Set("audit_asset_id", asset.ID)
	middleware.SetAssetAuditState(c, nil, asset)

	// Save to Redis
	if h.redisClient != nil {
		if jsonData, err := json.Marshal(asset); err == nil {
			ctx := context.Background()
			if err := h.redisClient.Set(ctx, cacheKey, jsonData, 5*time.Minute).Err(); err != nil {
				log.Printf("Warning: failed to cache detail for %d: %v", uri.ID, err)
			}
		}
	}

	c.JSON(http.StatusOK, asset)
}

// ListAssetForSale creates a marketplace listing
// @Summary List asset for sale
// @Description Create a new marketplace listing for a tokenized asset
// @Tags marketplace
// @Accept json
// @Produce json
// @Param listing body validator.ListAssetSaleRequest true "Listing details"
// @Success 201 {object} models.Listing
// @Failure 400 {object} apperrors.ErrorResponse
// @Failure 404 {object} apperrors.ErrorResponse
// @Failure 500 {object} apperrors.ErrorResponse
// @Router /marketplace/list [post]
func (h *AssetHandler) ListAssetForSale(c *gin.Context) {
	var req validator.ListAssetSaleRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	validator.SanitizeStruct(&req)
	if err := validator.ValidateStruct(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// Ensure asset exists before creating a listing
	var asset models.Asset
	if err := h.db.First(&asset, req.AssetID).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Asset not found"})
		return
	}

	// A seller not in good compliance standing cannot list, regardless of
	// who ends up buying (#380).
	if h.transferValidator != nil {
		if err := h.transferValidator.ValidateSeller(req.SellerAddr); err != nil {
			var violation *services.TransferRestrictionViolation
			if errors.As(err, &violation) {
				c.JSON(http.StatusForbidden, gin.H{"error": violation.Error()})
				return
			}
			apperrors.AbortWithError(c, apperrors.Wrap(err, apperrors.CodeDatabaseError, "Failed to validate seller", http.StatusInternalServerError))
			return
		}
	}

	listingID := "listing_1"
	listing := models.Listing{
		AssetID:      req.AssetID,
		SellerAddr:   req.SellerAddr,
		Amount:       req.Amount,
		PricePerUnit: req.PricePerUnit,
		Active:       true,
		ListingID:    listingID,
	}

	err := h.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&listing).Error; err != nil {
			return err
		}
		store := eventstore.New(tx)
		_, err := store.Append(c.Request.Context(), listing.AssetID, models.PriceUpdated, map[string]interface{}{
			"listing_id": listing.ID, "price_per_unit": listing.PricePerUnit,
		}, nil, "")
		return err
	})
	if err != nil {
		apperrors.AbortWithError(c, apperrors.Wrap(err, apperrors.CodeDatabaseError, "Failed to create listing", http.StatusInternalServerError))
		return
	}
	BroadcastEvent(TopicMarketplace, EventListingCreated, gin.H{"listingId": listing.ID, "assetId": listing.AssetID})

	if h.redisClient != nil {
		ctx := context.Background()
		detailKey := fmt.Sprintf("kor:asset:detail:%d", req.AssetID)
		if err := h.redisClient.Del(ctx, detailKey).Err(); err != nil {
			log.Printf("Warning: failed to invalidate cache for asset %d: %v", req.AssetID, err)
		}
	}

	c.JSON(http.StatusCreated, listing)
}

// TransferAsset handles asset transfers
// @Summary Transfer asset ownership
// @Description Transfer asset tokens from one address to another
// @Tags marketplace
// @Accept json
// @Produce json
// @Param transfer body validator.TransferAssetRequest true "Transfer details"
// @Success 200 {object} models.Transaction
// @Failure 400 {object} apperrors.ErrorResponse
// @Failure 404 {object} apperrors.ErrorResponse
// @Failure 500 {object} apperrors.ErrorResponse
// @Router /marketplace/transfer [post]
func (h *AssetHandler) TransferAsset(c *gin.Context) {
	var req validator.TransferAssetRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	validator.SanitizeStruct(&req)
	if err := validator.ValidateStruct(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// Ensure asset exists before recording the transfer
	var asset models.Asset
	if err := h.db.First(&asset, req.AssetID).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Asset not found"})
		return
	}
	c.Set("audit_asset_id", asset.ID)

	// Enforce transfer restrictions before recording anything (#380) --
	// whitelist/KYC/AML status on both parties, mirroring the on-chain
	// checks in contracts/src/marketplace.rs. Previously this handler had
	// no compliance check at all, so a restricted transfer could be
	// recorded here even if the on-chain submission would later fail.
	if h.transferValidator != nil {
		if err := h.transferValidator.ValidateTransfer(req.FromAddress, req.ToAddress, req.AssetID, req.Amount); err != nil {
			var violation *services.TransferRestrictionViolation
			if errors.As(err, &violation) {
				c.JSON(http.StatusForbidden, gin.H{"error": violation.Error()})
				return
			}
			apperrors.AbortWithError(c, apperrors.Wrap(err, apperrors.CodeDatabaseError, "Failed to validate transfer", http.StatusInternalServerError))
			return
		}
	}
	if h.workflow != nil {
		if requester, ok := c.Get("user_id"); ok {
			if userID, ok := requester.(uint); ok {
				approval, err := h.workflow.CreateTransferRequest(c.Request.Context(), userID, services.TransferApprovalInput{AssetID: req.AssetID, FromAddress: req.FromAddress, ToAddress: req.ToAddress, Amount: req.Amount})
				if err == nil {
					c.JSON(http.StatusAccepted, gin.H{"message": "transfer awaiting approval", "approval_request": approval})
					return
				}
				if !errors.Is(err, services.ErrNoMatchingWorkflow) {
					c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create approval request"})
					return
				}
			}
		}
	}

	txHash := "tx_hash_placeholder"
	transaction := models.Transaction{
		AssetID:     req.AssetID,
		FromAddress: req.FromAddress,
		ToAddress:   req.ToAddress,
		Amount:      req.Amount,
		TxHash:      txHash,
		Status:      "pending",
		Memo:        req.Memo,
	}

	err := h.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&transaction).Error; err != nil {
			return err
		}
		if err := tx.Model(&asset).Update("owner_address", req.ToAddress).Error; err != nil {
			return err
		}
		store := eventstore.New(tx)
		_, err := store.Append(c.Request.Context(), asset.ID, models.OwnershipTransferred, map[string]interface{}{
			"from_address": req.FromAddress,
			"to_address":   req.ToAddress,
			"amount":       req.Amount,
		}, nil, "")
		return err
	})
	if err != nil {
		apperrors.AbortWithError(c, apperrors.Wrap(err, apperrors.CodeDatabaseError, "Failed to record transaction", http.StatusInternalServerError))
		return
	}
	BroadcastEvent(TopicAssets, EventAssetUpdated, gin.H{"assetId": asset.ID, "ownerAddress": req.ToAddress})

	if h.emailService != nil {
		if err := h.notifyTransactionParticipants(&transaction); err != nil {
			log.Printf("failed to queue transaction confirmation email: %v", err)
		}
	}

	if h.redisClient != nil {
		ctx := context.Background()
		detailKey := fmt.Sprintf("kor:asset:detail:%d", req.AssetID)
		if err := h.redisClient.Del(ctx, detailKey).Err(); err != nil {
			log.Printf("Warning: failed to invalidate cache for asset %d: %v", req.AssetID, err)
		}
	}

	c.JSON(http.StatusOK, transaction)
}

// UpdateMetadata updates the NFT metadata URI and hash for an asset
func (h *AssetHandler) UpdateMetadata(c *gin.Context) {
	var req validator.UpdateMetadataRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		apperrors.AbortWithError(c, apperrors.NewValidationError("Invalid request data", err))
		return
	}

	var asset models.Asset
	if err := h.db.First(&asset, req.AssetID).Error; err != nil {
		apperrors.AbortWithError(c, apperrors.NewNotFoundError("Asset not found"))
		return
	}
	before := asset

	if asset.IsImmutable {
		apperrors.AbortWithError(c, apperrors.NewForbiddenError("Metadata is immutable after minting"))
		return
	}

	// Snapshot current state before mutation so it can be reverted later.
	changedBy, _ := c.Get("user_id")
	var changedByID uint
	if id, ok := changedBy.(uint); ok {
		changedByID = id
	}
	if err := h.metadataService.RecordVersion(asset, changedByID, ""); err != nil {
		log.Printf("Warning: failed to record metadata version for asset %d: %v", asset.ID, err)
	}

	asset.MetadataURI = req.MetadataURI
	asset.MetadataHash = req.MetadataHash
	err := h.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Save(&asset).Error; err != nil {
			return err
		}
		store := eventstore.New(tx)
		_, err := store.Append(c.Request.Context(), asset.ID, models.MetadataUpdated, map[string]interface{}{
			"metadata_uri": asset.MetadataURI, "metadata_hash": asset.MetadataHash,
		}, nil, "")
		return err
	})
	if err != nil {
		apperrors.AbortWithError(c, apperrors.NewInternalError("Failed to update metadata"))
		return
	}
	BroadcastEvent(TopicAssets, EventAssetUpdated, gin.H{"assetId": asset.ID})
	c.Set("audit_asset_id", asset.ID)
	middleware.SetAssetAuditState(c, before, asset)
	h.indexAsset(asset)

	c.JSON(http.StatusOK, gin.H{
		"message":       "Metadata updated successfully",
		"metadata_uri":  asset.MetadataURI,
		"metadata_hash": asset.MetadataHash,
	})
}

// GetMetadata returns the metadata for an asset
func (h *AssetHandler) GetMetadata(c *gin.Context) {
	var uri validator.AssetIDUri
	if err := c.ShouldBindUri(&uri); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid asset ID"})
		return
	}

	var asset models.Asset
	if err := h.db.First(&asset, uri.ID).Error; err != nil {
		apperrors.AbortWithError(c, apperrors.NewNotFoundError("Asset not found"))
		return
	}

	result := models.NFTMetadata{
		Name:        asset.Name,
		Description: asset.Description,
		Image:       asset.ImageURL,
		ExternalURL: asset.MetadataURI,
		Attributes:  nil,
	}

	if asset.Metadata != "" {
		var attrs []models.NFTAttribute
		var props map[string]interface{}
		if err := json.Unmarshal([]byte(asset.Metadata), &props); err == nil {
			for k, v := range props {
				attrs = append(attrs, models.NFTAttribute{
					TraitType: k,
					Value:     v,
				})
			}
		}
		result.Attributes = attrs
		result.Properties = props
	}

	c.JSON(http.StatusOK, gin.H{
		"asset":         asset,
		"nft_metadata":  result,
		"metadata_uri":  asset.MetadataURI,
		"metadata_hash": asset.MetadataHash,
		"is_immutable":  asset.IsImmutable,
		"ipfs_cid":      asset.IPFSCID,
	})
}

// MakeMetadataImmutable marks asset metadata as immutable
func (h *AssetHandler) MakeMetadataImmutable(c *gin.Context) {
	var req validator.MakeImmutableRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		apperrors.AbortWithError(c, apperrors.NewValidationError("Invalid request data", err))
		return
	}

	var asset models.Asset
	if err := h.db.First(&asset, req.AssetID).Error; err != nil {
		apperrors.AbortWithError(c, apperrors.NewNotFoundError("Asset not found"))
		return
	}
	before := asset

	if asset.MetadataURI == "" {
		apperrors.AbortWithError(c, apperrors.NewBadRequestError("Set metadata URI before making immutable"))
		return
	}

	asset.IsImmutable = true
	if err := h.db.Save(&asset).Error; err != nil {
		apperrors.AbortWithError(c, apperrors.NewInternalError("Failed to make metadata immutable"))
		return
	}
	c.Set("audit_asset_id", asset.ID)
	middleware.SetAssetAuditState(c, before, asset)
	h.indexAsset(asset)

	c.JSON(http.StatusOK, gin.H{
		"message":      "Metadata is now immutable",
		"is_immutable": true,
	})
}

// GetOraclePrice returns the current price from the oracle for an asset symbol
func (h *AssetHandler) GetOraclePrice(c *gin.Context) {
	symbol := c.Query("symbol")
	if symbol == "" {
		apperrors.AbortWithError(c, apperrors.NewBadRequestError("Symbol query parameter is required"))
		return
	}

	oracleService := services.NewOraclePriceService()
	// Strict fetch: rejects stale or unavailable price data instead of serving
	// a value the contracts would refuse to settle against.
	feed, err := oracleService.FetchPriceStrict(symbol)
	if err != nil {
		apperrors.AbortWithError(c, apperrors.NewExternalServiceError("Failed to fetch a fresh price from oracle", err))
		return
	}

	c.JSON(http.StatusOK, feed)
}

// GetAssetOraclePrice returns the current oracle price for a specific asset
func (h *AssetHandler) GetAssetOraclePrice(c *gin.Context) {
	var uri validator.AssetIDUri
	if err := c.ShouldBindUri(&uri); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid asset ID"})
		return
	}

	var asset models.Asset
	if err := h.db.First(&asset, uri.ID).Error; err != nil {
		apperrors.AbortWithError(c, apperrors.NewNotFoundError("Asset not found"))
		return
	}

	oracleService := services.NewOraclePriceService()
	feed, err := oracleService.FetchPriceStrict(asset.Symbol)
	if err != nil {
		apperrors.AbortWithError(c, apperrors.NewExternalServiceError("Failed to fetch a fresh price from oracle", err))
		return
	}

	oracleService.UpdateFeed(asset.ID, feed)
	// Zero means "use the configured threshold" (five minutes by default).
	isStale := oracleService.IsStale(asset.ID, 0)

	c.JSON(http.StatusOK, gin.H{
		"asset_id":  asset.ID,
		"symbol":    asset.Symbol,
		"price":     feed.Price,
		"source":    feed.Source,
		"decimals":  feed.Decimals,
		"timestamp": feed.Timestamp,
		"is_stale":  isStale,
	})
}

// ExecuteBatch processes a batch of transactions atomically
func (h *AssetHandler) ExecuteBatch(c *gin.Context) {
	userID, exists := c.Get("user_id")
	if !exists {
		apperrors.AbortWithError(c, apperrors.NewUnauthorizedError("User not authenticated"))
		return
	}

	var req validator.BatchTransactionRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		apperrors.AbortWithError(c, apperrors.NewValidationError("Invalid batch request", err))
		return
	}

	if len(req.Operations) == 0 {
		apperrors.AbortWithError(c, apperrors.NewBadRequestError("Batch must contain at least one operation"))
		return
	}

	maxBatchSize := config.GetMaxBatchSize()
	if len(req.Operations) > maxBatchSize {
		apperrors.AbortWithError(c, apperrors.NewBadRequestError(fmt.Sprintf("Batch size limit exceeded: maximum allowed is %d operations (received %d)", maxBatchSize, len(req.Operations))))
		return
	}

	operationsJSON, _ := json.Marshal(req.Operations)

	startedAt := time.Now()
	batch := models.BatchTransaction{
		UserID:          userID.(uint),
		Operations:      string(operationsJSON),
		Status:          "processing",
		TotalOperations: len(req.Operations),
		StartedAt:       &startedAt,
	}

	if err := h.db.Create(&batch).Error; err != nil {
		apperrors.AbortWithError(c, apperrors.NewInternalError("Failed to create batch"))
		return
	}

	var completedOps int
	var failedOps int
	var lastError string
	results := make([]models.BatchOperationResult, 0, len(req.Operations))

	tx := h.db.Begin()

	for i, op := range req.Operations {
		switch op.Type {
		case "transfer":
			var asset models.Asset
			if err := tx.First(&asset, op.AssetID).Error; err != nil {
				failedOps++
				lastError = fmt.Sprintf("operation %d: asset not found", i)
				results = append(results, models.BatchOperationResult{Index: i, Type: op.Type, Error: lastError})
				continue
			}

			transaction := models.Transaction{
				AssetID:     op.AssetID,
				FromAddress: op.FromAddress,
				ToAddress:   op.ToAddress,
				Amount:      op.Amount,
				TxHash:      fmt.Sprintf("batch_%d_op_%d", batch.ID, i),
				Status:      "confirmed",
			}
			if err := tx.Create(&transaction).Error; err != nil {
				failedOps++
				lastError = fmt.Sprintf("operation %d: %v", i, err)
				results = append(results, models.BatchOperationResult{Index: i, Type: op.Type, Error: lastError})
				continue
			}
			completedOps++
			results = append(results, models.BatchOperationResult{Index: i, Type: op.Type, Success: true, TxHash: transaction.TxHash, ResourceID: transaction.TxHash})

		case "list":
			listing := models.Listing{
				AssetID:      op.AssetID,
				SellerAddr:   op.FromAddress,
				Amount:       op.Amount,
				PricePerUnit: 0,
				Active:       true,
				ListingID:    fmt.Sprintf("batch_listing_%d_%d", batch.ID, i),
			}
			if op.ExtraParams != nil {
				if price, ok := op.ExtraParams["price_per_unit"].(float64); ok {
					listing.PricePerUnit = int64(price)
				}
			}
			if err := tx.Create(&listing).Error; err != nil {
				failedOps++
				lastError = fmt.Sprintf("operation %d: %v", i, err)
				results = append(results, models.BatchOperationResult{Index: i, Type: op.Type, Error: lastError})
				continue
			}
			completedOps++
			results = append(results, models.BatchOperationResult{Index: i, Type: op.Type, Success: true, ResourceID: listing.ListingID})

		case "cancel_listing":
			var listingID string
			if op.ExtraParams != nil {
				if id, ok := op.ExtraParams["listing_id"].(string); ok {
					listingID = id
				}
			}
			if listingID == "" {
				failedOps++
				lastError = fmt.Sprintf("operation %d: listing_id required", i)
				results = append(results, models.BatchOperationResult{Index: i, Type: op.Type, Error: lastError})
				continue
			}
			var listing models.Listing
			if err := tx.Where("listing_id = ?", listingID).First(&listing).Error; err != nil {
				failedOps++
				lastError = fmt.Sprintf("operation %d: listing not found", i)
				results = append(results, models.BatchOperationResult{Index: i, Type: op.Type, Error: lastError})
				continue
			}
			if err := tx.Model(&models.Listing{}).Where("listing_id = ?", listingID).Update("active", false).Error; err != nil {
				failedOps++
				lastError = fmt.Sprintf("operation %d: %v", i, err)
				results = append(results, models.BatchOperationResult{Index: i, Type: op.Type, Error: lastError})
				continue
			}
			completedOps++
			previousActive := listing.Active
			results = append(results, models.BatchOperationResult{Index: i, Type: op.Type, Success: true, ResourceID: listingID, PreviousActive: &previousActive})

		default:
			failedOps++
			lastError = fmt.Sprintf("operation %d: unsupported type %s", i, op.Type)
			results = append(results, models.BatchOperationResult{Index: i, Type: op.Type, Error: lastError})
		}

		batch.CompletedCount = completedOps
		batch.FailedCount = failedOps
		batch.ProgressPercent = float64(i+1) / float64(batch.TotalOperations) * 100
		remaining := batch.TotalOperations - i - 1
		if i >= 0 && remaining > 0 {
			elapsed := time.Since(startedAt)
			batch.EstimatedSecondsRemaining = int64(elapsed.Seconds() * float64(remaining) / float64(i+1))
		}
		h.db.Model(&batch).Updates(map[string]interface{}{"completed_count": completedOps, "failed_count": failedOps, "progress_percent": batch.ProgressPercent, "estimated_seconds_remaining": batch.EstimatedSecondsRemaining})
		currentResult := results[len(results)-1]
		BroadcastEvent(TopicTransactions, EventBatchProgress, gin.H{
			"batch_id":         batch.ID,
			"completed":        completedOps,
			"failed":           failedOps,
			"total":            batch.TotalOperations,
			"progress_percent": batch.ProgressPercent,
			"operation":        currentResult,
		})
	}

	batch.CompletedCount = completedOps
	batch.FailedCount = failedOps
	batch.ErrorDetails = lastError
	resultsJSON, _ := json.Marshal(results)
	batch.OperationResults = string(resultsJSON)
	finishedAt := time.Now()
	batch.FinishedAt = &finishedAt
	batch.ProgressPercent = 100

	if failedOps > 0 && completedOps == 0 {
		tx.Rollback()
		batch.Status = "failed"
		batch.OperationResults = string(resultsJSON)
		h.db.Save(&batch)
		c.JSON(http.StatusBadRequest, gin.H{
			"error":             "All batch operations failed: " + lastError,
			"batch_id":          batch.ID,
			"status":            batch.Status,
			"progress_percent":  batch.ProgressPercent,
			"failed_operations": results,
			"total_operations":  batch.TotalOperations,
		})
		return
	}

	if failedOps > 0 {
		batch.Status = "completed_with_errors"
	} else {
		batch.Status = "completed"
	}

	tx.Commit()

	batch.TxHash = fmt.Sprintf("batch_tx_%d", batch.ID)
	h.db.Save(&batch)

	c.JSON(http.StatusCreated, gin.H{
		"message":           "Batch processed",
		"batch_id":          batch.ID,
		"status":            batch.Status,
		"total_operations":  batch.TotalOperations,
		"completed":         completedOps,
		"failed":            failedOps,
		"tx_hash":           batch.TxHash,
		"progress_percent":  batch.ProgressPercent,
		"operation_results": results,
		"failed_operations": func() []models.BatchOperationResult {
			failed := make([]models.BatchOperationResult, 0, failedOps)
			for _, result := range results {
				if !result.Success {
					failed = append(failed, result)
				}
			}
			return failed
		}(),
	})
}

// RollbackBatch compensates the database effects of a completed batch. It is
// deliberately explicit about unsupported operations: silently pretending to
// roll back an on-chain or externally-triggered operation would be unsafe.
// POST /batch/:id/rollback
func (h *AssetHandler) RollbackBatch(c *gin.Context) {
	userID, exists := c.Get("user_id")
	if !exists {
		apperrors.AbortWithError(c, apperrors.NewUnauthorizedError("User not authenticated"))
		return
	}
	var batch models.BatchTransaction
	if err := h.db.First(&batch, c.Param("id")).Error; err != nil {
		apperrors.AbortWithError(c, apperrors.NewNotFoundError("Batch not found"))
		return
	}
	if batch.UserID != userID.(uint) {
		apperrors.AbortWithError(c, apperrors.NewForbiddenError("Access denied"))
		return
	}
	if batch.Status != models.BatchStatusCompleted && batch.Status != models.BatchStatusCompletedWithErrors {
		apperrors.AbortWithError(c, apperrors.NewBadRequestError("Only completed batches can be rolled back"))
		return
	}
	var ops []models.BatchOperation
	if err := json.Unmarshal([]byte(batch.Operations), &ops); err != nil {
		apperrors.AbortWithError(c, apperrors.NewInternalError("Batch operations are invalid"))
		return
	}
	for _, op := range ops {
		if op.Type == "cancel_listing" {
			apperrors.AbortWithError(c, apperrors.NewBadRequestError("Batches containing cancel_listing cannot be rolled back"))
			return
		}
	}
	tx := h.db.Begin()
	for i, op := range ops {
		switch op.Type {
		case "transfer":
			if err := tx.Where("tx_hash = ?", fmt.Sprintf("batch_%d_op_%d", batch.ID, i)).Delete(&models.Transaction{}).Error; err != nil {
				tx.Rollback()
				apperrors.AbortWithError(c, apperrors.NewInternalError("Failed to roll back batch"))
				return
			}
		case "list":
			if err := tx.Model(&models.Listing{}).Where("listing_id = ?", fmt.Sprintf("batch_listing_%d_%d", batch.ID, i)).Update("active", false).Error; err != nil {
				tx.Rollback()
				apperrors.AbortWithError(c, apperrors.NewInternalError("Failed to roll back batch"))
				return
			}
		}
	}
	if err := tx.Model(&batch).Update("status", models.BatchStatusRolledBack).Error; err != nil {
		tx.Rollback()
		apperrors.AbortWithError(c, apperrors.NewInternalError("Failed to mark batch rolled back"))
		return
	}
	if err := tx.Commit().Error; err != nil {
		apperrors.AbortWithError(c, apperrors.NewInternalError("Failed to commit rollback"))
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "Batch rolled back", "batch_id": batch.ID, "status": models.BatchStatusRolledBack})
}

// GetBatchStatus returns the status of a batch transaction
func (h *AssetHandler) GetBatchStatus(c *gin.Context) {
	batchID := c.Param("id")
	if batchID == "" {
		apperrors.AbortWithError(c, apperrors.NewBadRequestError("Batch ID is required"))
		return
	}

	var batch models.BatchTransaction
	if err := h.db.First(&batch, batchID).Error; err != nil {
		apperrors.AbortWithError(c, apperrors.NewNotFoundError("Batch not found"))
		return
	}

	var operationResults []models.BatchOperationResult
	if batch.OperationResults != "" {
		if err := json.Unmarshal([]byte(batch.OperationResults), &operationResults); err != nil {
			operationResults = nil
		}
	}
	failedOperations := make([]models.BatchOperationResult, 0)
	for _, result := range operationResults {
		if !result.Success {
			failedOperations = append(failedOperations, result)
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"batch":             batch,
		"progress_percent":  batch.ProgressPercent,
		"completed":         batch.CompletedCount,
		"failed":            batch.FailedCount,
		"total_operations":  batch.TotalOperations,
		"operation_results": operationResults,
		"failed_operations": failedOperations,
	})
}

// ListBatchTransactions returns batch transactions for the authenticated user
func (h *AssetHandler) ListBatchTransactions(c *gin.Context) {
	userID, exists := c.Get("user_id")
	if !exists {
		apperrors.AbortWithError(c, apperrors.NewUnauthorizedError("User not authenticated"))
		return
	}

	var query validator.BatchStatusQuery
	if err := c.ShouldBindQuery(&query); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	page := query.Page
	if page == 0 {
		page = 1
	}
	limit := clampPageLimit(query.Limit)

	var batches []models.BatchTransaction
	var total int64
	dbQuery := h.db.Model(&models.BatchTransaction{}).Where("user_id = ?", userID).Order("created_at desc")
	if query.Status != "" {
		dbQuery = dbQuery.Where("status = ?", query.Status)
	}

	paginationRes, err := utils.Paginate(dbQuery, c, page, limit, &total, &batches)
	if err != nil {
		apperrors.AbortWithError(c, apperrors.NewDatabaseError("Failed to fetch batches", err))
		return
	}

	c.JSON(http.StatusOK, paginationRes)
}

func (h *AssetHandler) notifyTransactionParticipants(transaction *models.Transaction) error {
	participants := map[string]struct{}{}
	for _, addr := range []string{transaction.FromAddress, transaction.ToAddress} {
		participants[addr] = struct{}{}
	}

	for addr := range participants {
		var user models.User
		if err := h.db.Select("email", "username").Where("stellar_address = ?", addr).First(&user).Error; err != nil {
			continue
		}
		if err := h.emailService.SendTransactionConfirmation(user.Email, user.Username, transaction.TxHash, transaction.Amount, transaction.AssetID, transaction.FromAddress, transaction.ToAddress); err != nil {
			return err
		}
	}
	return nil
}

// BulkTokenizeAssets handles CSV/JSON bulk asset upload and tokenization.
// POST /api/v1/assets/bulk-upload
func (h *AssetHandler) BulkTokenizeAssets(c *gin.Context) {
	userID, exists := c.Get("userID")
	if !exists {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}

	fh, err := c.FormFile("file")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "file is required (multipart field: file)"})
		return
	}

	format, valErr := validator.ValidateBulkUploadFile(fh)
	if valErr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": valErr.Error()})
		return
	}

	f, err := fh.Open()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not open uploaded file"})
		return
	}
	defer f.Close()

	svc := services.NewBulkImportService(h.db)

	var rows []models.BulkAssetRow
	var rowErrs []models.BulkAssetRowError
	if format == "csv" {
		rows, rowErrs = svc.ParseCSV(f)
	} else {
		rows, rowErrs = svc.ParseJSON(f)
	}

	if len(rowErrs) > 0 && len(rows) == 0 {
		c.JSON(http.StatusUnprocessableEntity, gin.H{
			"error":  "validation failed — no rows could be processed",
			"errors": rowErrs,
		})
		return
	}

	uid, _ := userID.(uint)
	job := &models.ImportJob{
		UserID:   uid,
		Filename: fh.Filename,
		Format:   format,
		Status:   "pending",
	}
	if err := h.db.Create(job).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not create import job"})
		return
	}

	go svc.ProcessRows(job, rows)

	c.JSON(http.StatusAccepted, gin.H{
		"success":        true,
		"message":        "import job queued",
		"job_id":         job.ID,
		"total_rows":     len(rows),
		"skipped_rows":   len(rowErrs),
		"skipped_errors": rowErrs,
	})
}

// GetImportJob returns the status of a bulk import job.
// GET /api/v1/assets/bulk-upload/:job_id
func (h *AssetHandler) GetImportJob(c *gin.Context) {
	jobID, err := strconv.ParseUint(c.Param("job_id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid job_id"})
		return
	}

	var job models.ImportJob
	if err := h.db.First(&job, jobID).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "import job not found"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"success": true, "data": job})
}

// GetExchangeRates returns current exchange rates for supported currencies.
// GET /api/v1/currencies/rates
func (h *AssetHandler) GetExchangeRates(c *gin.Context) {
	svc := services.NewCurrencyService(h.redisClient, "https://open.er-api.com/v6/latest")
	rates, err := svc.GetRates(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "currency service unavailable"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": rates})
}

// ConvertCurrency converts an amount between two currencies.
// GET /api/v1/currencies/convert?amount=100&from=USD&to=EUR
func (h *AssetHandler) ConvertCurrency(c *gin.Context) {
	amountStr := c.Query("amount")
	from := strings.ToUpper(c.Query("from"))
	to := strings.ToUpper(c.Query("to"))

	if amountStr == "" || from == "" || to == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "amount, from, and to are required"})
		return
	}

	amount, err := strconv.ParseFloat(amountStr, 64)
	if err != nil || amount <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "amount must be a positive number"})
		return
	}

	if !services.IsSupportedCurrency(from) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "unsupported 'from' currency", "supported": services.SupportedCurrencies})
		return
	}
	if !services.IsSupportedCurrency(to) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "unsupported 'to' currency", "supported": services.SupportedCurrencies})
		return
	}

	svc := services.NewCurrencyService(h.redisClient, "https://open.er-api.com/v6/latest")
	converted, err := svc.Convert(c.Request.Context(), amount, from, to)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success":   true,
		"from":      from,
		"to":        to,
		"amount":    amount,
		"converted": converted,
	})
}

// ListMetadataVersions returns all recorded metadata versions for an asset.
// GET /assets/:id/metadata/versions
func (h *AssetHandler) ListMetadataVersions(c *gin.Context) {
	var uri validator.AssetIDUri
	if err := c.ShouldBindUri(&uri); err != nil {
		apperrors.AbortWithError(c, apperrors.NewBadRequestError("Invalid asset ID"))
		return
	}

	var asset models.Asset
	if err := h.db.First(&asset, uri.ID).Error; err != nil {
		apperrors.AbortWithError(c, apperrors.NewNotFoundError("Asset not found"))
		return
	}

	versions, err := h.metadataService.ListVersions(uri.ID)
	if err != nil {
		apperrors.AbortWithError(c, apperrors.NewDatabaseError("Failed to fetch metadata versions", err))
		return
	}

	c.JSON(http.StatusOK, gin.H{"asset_id": uri.ID, "versions": versions})
}

// GetMetadataVersion returns a specific historical metadata version for an asset.
// GET /assets/:id/metadata/versions/:version
func (h *AssetHandler) GetMetadataVersion(c *gin.Context) {
	var uri validator.AssetIDUri
	if err := c.ShouldBindUri(&uri); err != nil {
		apperrors.AbortWithError(c, apperrors.NewBadRequestError("Invalid asset ID"))
		return
	}

	versionStr := c.Param("version")
	versionNum, err := strconv.Atoi(versionStr)
	if err != nil || versionNum < 1 {
		apperrors.AbortWithError(c, apperrors.NewBadRequestError("Invalid version number"))
		return
	}

	version, err := h.metadataService.GetVersion(uri.ID, versionNum)
	if err != nil {
		apperrors.AbortWithError(c, apperrors.NewNotFoundError("Metadata version not found"))
		return
	}

	c.JSON(http.StatusOK, version)
}

// RevertMetadataVersion reverts an asset's metadata to a prior version.
// POST /assets/:id/metadata/versions/:version/revert
func (h *AssetHandler) RevertMetadataVersion(c *gin.Context) {
	var uri validator.AssetIDUri
	if err := c.ShouldBindUri(&uri); err != nil {
		apperrors.AbortWithError(c, apperrors.NewBadRequestError("Invalid asset ID"))
		return
	}

	versionStr := c.Param("version")
	versionNum, err := strconv.Atoi(versionStr)
	if err != nil || versionNum < 1 {
		apperrors.AbortWithError(c, apperrors.NewBadRequestError("Invalid version number"))
		return
	}

	var asset models.Asset
	if err := h.db.First(&asset, uri.ID).Error; err != nil {
		apperrors.AbortWithError(c, apperrors.NewNotFoundError("Asset not found"))
		return
	}

	if asset.IsImmutable {
		apperrors.AbortWithError(c, apperrors.NewForbiddenError("Metadata is immutable and cannot be reverted"))
		return
	}

	revertedBy, _ := c.Get("user_id")
	var revertedByID uint
	if id, ok := revertedBy.(uint); ok {
		revertedByID = id
	}

	if err := h.metadataService.RevertToVersion(&asset, versionNum, revertedByID); err != nil {
		apperrors.AbortWithError(c, apperrors.NewInternalError("Failed to revert metadata"))
		return
	}
	h.indexAsset(asset)

	c.JSON(http.StatusOK, gin.H{
		"message":       "Metadata reverted successfully",
		"asset_id":      asset.ID,
		"metadata_uri":  asset.MetadataURI,
		"metadata_hash": asset.MetadataHash,
	})
}

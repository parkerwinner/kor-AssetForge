-- Migration 0045: Composite indexes for multi-column WHERE + ORDER BY created_at (#476)
--
-- Renumbered from 0043 during conflict resolution with current main
-- (0043/0044 were taken by device_tokens, asset_events and
-- 0044_add_composite_and_fk_indexes). The three indexes that 0044 already
-- added (idx_transactions_asset_created_at, idx_payments_user_created_at,
-- idx_payments_status_created_at) are not repeated here, so this migration
-- adds the remaining 22 composite indexes only.
--
-- Audit summary (all *.up.sql migrations through 0042):
--   * 89 tables, 113 foreign-key columns, 246 existing indexes.
--   * Every foreign-key column already has a leading-column index or unique
--     constraint (migration 0040 closed the FK gaps for #308), so this
--     migration adds no further single-column FK indexes.
--   * The remaining gap is composite coverage: handlers/services filter by
--     an equality column (user_id / asset_id / status / active) and then
--     sort by created_at DESC, which today needs a separate sort step (or a
--     scan of a single-column index plus filtering) as tables grow.
--
-- Each index below maps to an observed query shape in the backend; the
-- equality column leads and created_at DESC is last, per the convention in
-- docs/DATABASE_SCHEMA.md ("Leading Column Ordering in Composite Indexes").
-- IF NOT EXISTS keeps the migration idempotent. Plain (non-
-- CONCURRENT) creation matches every prior index migration in this repo and
-- is required because golang-migrate runs each file in a transaction;
-- see docs/DATABASE_OPTIMIZATION.md for the large-table CONCURRENTLY note.

-- Marketplace: active listings, newest first; and active listings per asset.
CREATE INDEX IF NOT EXISTS idx_listings_active_created_at
    ON listings (active, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_listings_asset_active_created_at
    ON listings (asset_id, active, created_at DESC);

-- Transaction history per status, newest first
-- (per-asset index already added by 0044).
CREATE INDEX IF NOT EXISTS idx_transactions_status_created_at
    ON transactions (status, created_at DESC);

-- Payment history indexes (per user / per status) were already
-- added by 0044, so they are not repeated here.

-- Notification feed per user, newest first
-- (handlers/notifications.go: WHERE user_id = ? ORDER BY created_at DESC).
CREATE INDEX IF NOT EXISTS idx_notifications_user_created_at
    ON notifications (user_id, created_at DESC);

-- Webhook delivery logs per subscription, newest first
-- (handlers/outgoing_webhooks.go: WHERE subscription_id = ?
--  ORDER BY created_at DESC), plus retry-queue polling by status/due time.
CREATE INDEX IF NOT EXISTS idx_webhook_delivery_logs_subscription_created_at
    ON webhook_delivery_logs (subscription_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_webhook_delivery_logs_status_next_retry
    ON webhook_delivery_logs (status, next_retry_at);

-- P2P order book: open orders (optionally per asset), newest first.
CREATE INDEX IF NOT EXISTS idx_p2p_orders_status_asset_created_at
    ON p2p_orders (status, asset_id, created_at DESC);

-- Admin/review queues filtered by status, newest first.
CREATE INDEX IF NOT EXISTS idx_disputes_status_created_at
    ON disputes (status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_kyc_records_status_created_at
    ON kyc_records (status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_approval_requests_status_created_at
    ON approval_requests (status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_indexed_events_status_created_at
    ON indexed_events (status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_multi_sig_proposals_status_created_at
    ON multi_sig_proposals (status, created_at DESC);

-- Per-user histories, newest first
-- (services/referral_service.go: WHERE referrer_id = ? [AND status = ?]
--  ORDER BY created_at DESC; services/report_scheduler.go:
--  WHERE user_id = ? ORDER BY created_at DESC).
CREATE INDEX IF NOT EXISTS idx_referrals_referrer_status_created_at
    ON referrals (referrer_id, status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_scheduled_reports_user_created_at
    ON scheduled_reports (user_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_kyc_records_user_created_at
    ON kyc_records (user_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_approval_requests_requester_created_at
    ON approval_requests (requester_user_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_stake_positions_user_active_created_at
    ON stake_positions (user_id, active, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_data_export_requests_user_status_created_at
    ON data_export_requests (user_id, status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_import_jobs_user_status_created_at
    ON import_jobs (user_id, status, created_at DESC);

-- Rentals by status (optionally per asset), newest first.
CREATE INDEX IF NOT EXISTS idx_rentals_status_asset_created_at
    ON rentals (status, asset_id, created_at DESC);

-- Reward history per asset, newest first
-- (handlers/staking.go: WHERE asset_id = ? ORDER BY created_at DESC).
CREATE INDEX IF NOT EXISTS idx_reward_distributions_asset_created_at
    ON reward_distributions (asset_id, created_at DESC);

-- Newest users first (admin/user listings sort by created_at; users had no
-- created_at index at all).
CREATE INDEX IF NOT EXISTS idx_users_created_at
    ON users (created_at DESC);

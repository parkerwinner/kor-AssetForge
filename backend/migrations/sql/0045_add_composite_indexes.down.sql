-- Rollback 0045: Drop composite indexes added for #476 (reverse order).

DROP INDEX IF EXISTS idx_users_created_at;
DROP INDEX IF EXISTS idx_reward_distributions_asset_created_at;
DROP INDEX IF EXISTS idx_rentals_status_asset_created_at;
DROP INDEX IF EXISTS idx_import_jobs_user_status_created_at;
DROP INDEX IF EXISTS idx_data_export_requests_user_status_created_at;
DROP INDEX IF EXISTS idx_stake_positions_user_active_created_at;
DROP INDEX IF EXISTS idx_approval_requests_requester_created_at;
DROP INDEX IF EXISTS idx_kyc_records_user_created_at;
DROP INDEX IF EXISTS idx_scheduled_reports_user_created_at;
DROP INDEX IF EXISTS idx_referrals_referrer_status_created_at;
DROP INDEX IF EXISTS idx_multi_sig_proposals_status_created_at;
DROP INDEX IF EXISTS idx_indexed_events_status_created_at;
DROP INDEX IF EXISTS idx_approval_requests_status_created_at;
DROP INDEX IF EXISTS idx_kyc_records_status_created_at;
DROP INDEX IF EXISTS idx_disputes_status_created_at;
DROP INDEX IF EXISTS idx_p2p_orders_status_asset_created_at;
DROP INDEX IF EXISTS idx_webhook_delivery_logs_status_next_retry;
DROP INDEX IF EXISTS idx_webhook_delivery_logs_subscription_created_at;
DROP INDEX IF EXISTS idx_notifications_user_created_at;
DROP INDEX IF EXISTS idx_transactions_status_created_at;
DROP INDEX IF EXISTS idx_listings_asset_active_created_at;
DROP INDEX IF EXISTS idx_listings_active_created_at;

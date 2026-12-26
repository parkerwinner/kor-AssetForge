#!/usr/bin/env bash
# backup_db.sh — Create a verified PostgreSQL backup and optionally upload to S3.
#
# Connection (one of):
#   DATABASE_URL            PostgreSQL connection string, or
#   PGDATABASE (+ PGHOST/PGPORT/PGUSER/PGPASSWORD)  standard libpq variables
#
# Optional:
#   BACKUP_S3_BUCKET        S3 bucket name (upload skipped if not set; if set,
#                           a missing aws CLI or a failed upload is an error)
#   BACKUP_S3_REGION        AWS region (default: us-east-1)
#   BACKUP_S3_PREFIX        S3 key prefix (default: kor-assetforge/backups)
#   BACKUP_TEMP_DIR         Local output directory (default: backups/)
#   BACKUP_RETENTION_DAYS   Days to keep local backups (default: 30)
#   BACKUP_VERIFY           "false" to skip pg_restore -l verification
#   BACKUP_METRICS_FILE     node_exporter textfile path; on success writes
#                           kor_backup_last_success_timestamp_seconds
#                           (see monitoring/alerts/backup-alerts.yml)
#
# Exit codes: 0 success, 1 usage/config error, 2 dump/verify/upload failure.
# A failed backup always exits non-zero so cron/monitoring can alert on it;
# it never reports success for a backup that was not taken.

set -euo pipefail

usage() {
    cat <<'EOF'
Usage: scripts/backup_db.sh [--dry-run] [--help]

Creates a timestamped PostgreSQL custom-format dump
(assetforge_YYYYMMDD_HHMMSS.dump) plus a .sha256 sidecar, verifies it with
pg_restore -l, optionally uploads both to S3, and prunes local backups
older than BACKUP_RETENTION_DAYS.

Environment:
  DATABASE_URL            connection string (or use PGDATABASE/PGHOST/...)
  BACKUP_S3_BUCKET        if set, upload to s3://$BACKUP_S3_BUCKET/$BACKUP_S3_PREFIX/
  BACKUP_S3_REGION        default: us-east-1
  BACKUP_S3_PREFIX        default: kor-assetforge/backups
  BACKUP_TEMP_DIR         default: backups/
  BACKUP_RETENTION_DAYS   default: 30
  BACKUP_VERIFY           set to "false" to skip archive verification
  BACKUP_METRICS_FILE     optional node_exporter textfile to update on success

Options:
  --dry-run   print what would happen and exit without dumping
  -h, --help  show this help
EOF
}

DRY_RUN=false
for arg in "$@"; do
    case "$arg" in
        --dry-run) DRY_RUN=true ;;
        -h|--help) usage; exit 0 ;;
        *) echo "[backup] ERROR: unknown argument: $arg" >&2; usage >&2; exit 1 ;;
    esac
done

log() { echo "[backup] $*"; }
die() { echo "[backup] ERROR: $*" >&2; exit "${2:-1}"; }

# --- Load backend/.env if present (KEY=VALUE only, never executed) ---
# Existing environment variables win; the file only fills gaps.
if [ -f backend/.env ]; then
    while IFS='=' read -r key value || [ -n "$key" ]; do
        case "$key" in
            ''|'#'*) continue ;;
        esac
        if printf '%s' "$key" | grep -Eq '^[A-Z_][A-Z0-9_]*$' \
            && [ -z "${!key:-}" ]; then
            value="${value%\"}"; value="${value#\"}"
            value="${value%\'}"; value="${value#\'}"
            export "$key=$value"
        fi
    done < backend/.env
fi

DATABASE_URL="${DATABASE_URL:-}"
BACKUP_S3_BUCKET="${BACKUP_S3_BUCKET:-}"
BACKUP_S3_REGION="${BACKUP_S3_REGION:-us-east-1}"
BACKUP_S3_PREFIX="${BACKUP_S3_PREFIX:-kor-assetforge/backups}"
BACKUP_TEMP_DIR="${BACKUP_TEMP_DIR:-backups}"
BACKUP_RETENTION_DAYS="${BACKUP_RETENTION_DAYS:-30}"
BACKUP_VERIFY="${BACKUP_VERIFY:-true}"
BACKUP_METRICS_FILE="${BACKUP_METRICS_FILE:-}"

case "$BACKUP_RETENTION_DAYS" in
    ''|*[!0-9]*) die "BACKUP_RETENTION_DAYS must be a non-negative integer (got: $BACKUP_RETENTION_DAYS)" ;;
esac

if [ -z "$DATABASE_URL" ] && [ -z "${PGDATABASE:-}" ]; then
    die "DATABASE_URL or PGDATABASE is required (no default credentials are assumed)"
fi

TIMESTAMP="$(date -u +%Y%m%d_%H%M%S)"
BACKUP_FILE="${BACKUP_TEMP_DIR}/assetforge_${TIMESTAMP}.dump"

if [ "$DRY_RUN" = "true" ]; then
    log "DRY RUN: would create ${BACKUP_FILE} (pg_dump -Fc)"
    if [ "$BACKUP_VERIFY" != "false" ]; then
        log "DRY RUN: would verify the archive with pg_restore -l"
    fi
    if [ -n "$BACKUP_S3_BUCKET" ]; then
        log "DRY RUN: would upload to s3://${BACKUP_S3_BUCKET}/${BACKUP_S3_PREFIX}/$(basename "$BACKUP_FILE")"
    else
        log "DRY RUN: BACKUP_S3_BUCKET unset, S3 upload would be skipped"
    fi
    log "DRY RUN: would prune local backups older than ${BACKUP_RETENTION_DAYS} days"
    exit 0
fi

command -v pg_dump >/dev/null 2>&1 \
    || die "pg_dump not found in PATH; backup NOT taken" 2
if [ "$BACKUP_VERIFY" != "false" ]; then
    command -v pg_restore >/dev/null 2>&1 \
        || die "pg_restore not found in PATH; cannot verify backup (set BACKUP_VERIFY=false to override)" 2
fi
if [ -n "$BACKUP_S3_BUCKET" ]; then
    command -v aws >/dev/null 2>&1 \
        || die "BACKUP_S3_BUCKET is set but aws CLI not found; backup would not reach S3" 2
fi

mkdir -p "$BACKUP_TEMP_DIR"

# Dump to a .partial file first so a failed/interrupted dump never leaves a
# file that looks like a usable backup.
PARTIAL_FILE="${BACKUP_FILE}.partial"
cleanup_partial() { rm -f "$PARTIAL_FILE"; }
trap cleanup_partial EXIT

log "Starting backup at $(date -u)"
if [ -n "$DATABASE_URL" ]; then
    pg_dump -Fc --no-password -f "$PARTIAL_FILE" "$DATABASE_URL" \
        || die "pg_dump failed" 2
else
    # libpq reads PGHOST/PGPORT/PGUSER/PGPASSWORD/PGDATABASE from the env.
    pg_dump -Fc --no-password -f "$PARTIAL_FILE" \
        || die "pg_dump failed" 2
fi

[ -s "$PARTIAL_FILE" ] || die "pg_dump produced an empty file" 2

if [ "$BACKUP_VERIFY" != "false" ]; then
    log "Verifying backup integrity..."
    pg_restore -l "$PARTIAL_FILE" >/dev/null \
        || die "integrity check failed; discarding corrupt dump" 2
    log "Integrity check passed."
fi

mv "$PARTIAL_FILE" "$BACKUP_FILE"
trap - EXIT
log "Dump complete: ${BACKUP_FILE} ($(du -sh "$BACKUP_FILE" | cut -f1))"

# --- Checksum sidecar (verified by scripts/restore_backup.sh) ---
if command -v sha256sum >/dev/null 2>&1; then
    (cd "$BACKUP_TEMP_DIR" && sha256sum "$(basename "$BACKUP_FILE")" \
        > "$(basename "$BACKUP_FILE").sha256")
    log "Checksum written: ${BACKUP_FILE}.sha256"
else
    log "WARNING: sha256sum not found; no checksum sidecar written"
fi

# --- Upload to S3 (optional, only when a bucket is configured) ---
if [ -n "$BACKUP_S3_BUCKET" ]; then
    S3_KEY="${BACKUP_S3_PREFIX}/$(basename "$BACKUP_FILE")"
    log "Uploading to s3://${BACKUP_S3_BUCKET}/${S3_KEY}..."
    aws s3 cp "$BACKUP_FILE" "s3://${BACKUP_S3_BUCKET}/${S3_KEY}" \
        --region "$BACKUP_S3_REGION" \
        --sse AES256 \
        || die "S3 upload failed (local backup kept at ${BACKUP_FILE})" 2
    if [ -f "${BACKUP_FILE}.sha256" ]; then
        aws s3 cp "${BACKUP_FILE}.sha256" "s3://${BACKUP_S3_BUCKET}/${S3_KEY}.sha256" \
            --region "$BACKUP_S3_REGION" \
            --sse AES256 \
            || die "S3 checksum upload failed (dump itself uploaded)" 2
    fi
    log "Upload complete."
fi

# --- Enforce local retention policy ---
log "Removing local backups older than ${BACKUP_RETENTION_DAYS} days..."
find "$BACKUP_TEMP_DIR" -name "assetforge_*.dump" -type f \
    -mtime "+${BACKUP_RETENTION_DAYS}" -exec rm -v {} \;
find "$BACKUP_TEMP_DIR" -name "assetforge_*.dump.sha256" -type f \
    -mtime "+${BACKUP_RETENTION_DAYS}" -exec rm -v {} \;

# --- Optional success metric for node_exporter textfile collector ---
if [ -n "$BACKUP_METRICS_FILE" ]; then
    metrics_tmp="${BACKUP_METRICS_FILE}.tmp.$$"
    {
        echo "# HELP kor_backup_last_success_timestamp_seconds Unix time of the last successful database backup."
        echo "# TYPE kor_backup_last_success_timestamp_seconds gauge"
        echo "kor_backup_last_success_timestamp_seconds $(date -u +%s)"
        echo "# HELP kor_backup_last_size_bytes Size of the last successful database backup."
        echo "# TYPE kor_backup_last_size_bytes gauge"
        echo "kor_backup_last_size_bytes $(wc -c < "$BACKUP_FILE" | tr -d ' ')"
    } > "$metrics_tmp"
    mv "$metrics_tmp" "$BACKUP_METRICS_FILE"
    log "Metrics written: ${BACKUP_METRICS_FILE}"
fi

log "Completed at $(date -u): ${BACKUP_FILE}"

# --- Scheduling ---
# Daily full backup at 03:00 UTC (RPO 24h):
# 0 3 * * * /path/to/kor-AssetForge/scripts/backup_db.sh >> /var/log/assetforge_backup.log 2>&1
# Hourly dumps (RPO 1h, higher load — see docs/DISASTER_RECOVERY.md §1/§7):
# 0 * * * * /path/to/kor-AssetForge/scripts/backup_db.sh >> /var/log/assetforge_backup.log 2>&1

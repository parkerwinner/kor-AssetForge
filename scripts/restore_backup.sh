#!/usr/bin/env bash
# restore_backup.sh — Restore a PostgreSQL backup produced by scripts/backup_db.sh.
#
# Connection (one of):
#   DATABASE_URL            Target PostgreSQL connection string, or
#   PGDATABASE (+ PGHOST/PGPORT/PGUSER/PGPASSWORD)  standard libpq variables
#
# Backup source (choose one):
#   BACKUP_FILE             Path to a local .dump file
#   BACKUP_S3_BUCKET        S3 bucket holding the backup (latest is downloaded
#                           if BACKUP_FILE is unset)
#
# Optional:
#   BACKUP_S3_REGION        AWS region (default: us-east-1)
#   BACKUP_S3_PREFIX        S3 key prefix (default: kor-assetforge/backups)
#   BACKUP_S3_KEY           Explicit S3 object key to restore
#   RESTORE_CLEAN           "true" to drop objects before restore (destructive;
#                           also requires RESTORE_CONFIRM=RESTORE or
#                           --confirm-restore, otherwise the script refuses)
#   RESTORE_CONFIRM         Must be exactly "RESTORE" for a clean restore
#   RESTORE_TEMP_DIR        Local download directory (default: /tmp/kor-restore)
#   RESTORE_JOBS            Parallel restore jobs (default: 4)
#   RESTORE_VERIFY          "false" to skip post-restore verification
#
# If a "<backup>.sha256" sidecar exists next to the dump, it is verified
# before the target database is touched.
#
# Exit codes:
#   0 success, 1 usage/config error (including refused destructive restore),
#   2 restore/checksum failure, 3 verification failure

set -euo pipefail

usage() {
    cat <<'EOF'
Usage: scripts/restore_backup.sh [--dry-run] [--confirm-restore] [--help]

Restores a backup created by scripts/backup_db.sh into the target database.

Environment:
  DATABASE_URL        target connection string (or PGDATABASE/PGHOST/...)
  BACKUP_FILE         local .dump to restore, or
  BACKUP_S3_BUCKET    bucket to download the latest backup from
  BACKUP_S3_KEY       explicit S3 key (optional)
  RESTORE_CLEAN       "true" drops existing objects first (destructive)
  RESTORE_CONFIRM     must be exactly "RESTORE" when RESTORE_CLEAN=true
  RESTORE_JOBS        parallel jobs (default: 4)
  RESTORE_VERIFY      set to "false" to skip post-restore verification

Options:
  --dry-run           validate inputs and print the plan; restore nothing
  --confirm-restore   explicit confirmation for a destructive clean restore
                      (equivalent to RESTORE_CONFIRM=RESTORE)
  -h, --help          show this help
EOF
}

DRY_RUN=false
CONFIRM_FLAG=false
for arg in "$@"; do
    case "$arg" in
        --dry-run) DRY_RUN=true ;;
        --confirm-restore) CONFIRM_FLAG=true ;;
        -h|--help) usage; exit 0 ;;
        *) echo "[restore] ERROR: unknown argument: $arg" >&2; usage >&2; exit 1 ;;
    esac
done

log() { echo "[restore] $*"; }
die() { echo "[restore] ERROR: $*" >&2; exit "${2:-1}"; }

DATABASE_URL="${DATABASE_URL:-}"
BACKUP_FILE="${BACKUP_FILE:-}"
BACKUP_S3_BUCKET="${BACKUP_S3_BUCKET:-}"
BACKUP_S3_REGION="${BACKUP_S3_REGION:-us-east-1}"
BACKUP_S3_PREFIX="${BACKUP_S3_PREFIX:-kor-assetforge/backups}"
BACKUP_S3_KEY="${BACKUP_S3_KEY:-}"
RESTORE_CLEAN="${RESTORE_CLEAN:-false}"
RESTORE_CONFIRM="${RESTORE_CONFIRM:-}"
RESTORE_TEMP_DIR="${RESTORE_TEMP_DIR:-/tmp/kor-restore}"
RESTORE_JOBS="${RESTORE_JOBS:-4}"
RESTORE_VERIFY="${RESTORE_VERIFY:-true}"

case "$RESTORE_JOBS" in
    ''|*[!0-9]*) die "RESTORE_JOBS must be a positive integer (got: $RESTORE_JOBS)" ;;
esac

if [ -z "$DATABASE_URL" ] && [ -z "${PGDATABASE:-}" ]; then
    die "DATABASE_URL or PGDATABASE is required"
fi
if [ -z "$BACKUP_FILE" ] && [ -z "$BACKUP_S3_BUCKET" ]; then
    die "BACKUP_FILE or BACKUP_S3_BUCKET is required"
fi

# --- Destructive-restore gate: checked before anything is downloaded or
# --- the target database is touched. ---
if [ "$RESTORE_CLEAN" = "true" ] \
    && [ "$RESTORE_CONFIRM" != "RESTORE" ] \
    && [ "$CONFIRM_FLAG" != "true" ]; then
    die "RESTORE_CLEAN=true is destructive (drops existing objects). Refusing without explicit confirmation: set RESTORE_CONFIRM=RESTORE or pass --confirm-restore."
fi

if [ "$DRY_RUN" = "true" ]; then
    if [ -n "$BACKUP_FILE" ]; then
        [ -f "$BACKUP_FILE" ] || die "backup file not found: ${BACKUP_FILE}"
        log "DRY RUN: would restore local file ${BACKUP_FILE}"
    else
        log "DRY RUN: would download ${BACKUP_S3_KEY:-the latest backup} from s3://${BACKUP_S3_BUCKET}/${BACKUP_S3_PREFIX}/"
    fi
    if [ "$RESTORE_CLEAN" = "true" ]; then
        log "DRY RUN: RESTORE_CLEAN=true (confirmation present); would pass --clean --if-exists"
    else
        log "DRY RUN: non-destructive restore (no --clean)"
    fi
    log "DRY RUN: would run pg_restore -j ${RESTORE_JOBS} against the configured target; nothing was restored"
    exit 0
fi

command -v pg_restore >/dev/null 2>&1 || die "pg_restore not found in PATH"

# --- Resolve the backup file (local or S3) ---
if [ -z "$BACKUP_FILE" ]; then
    command -v aws >/dev/null 2>&1 || die "aws CLI required when BACKUP_FILE is not set"
    mkdir -p "$RESTORE_TEMP_DIR"

    if [ -z "$BACKUP_S3_KEY" ]; then
        log "Resolving latest backup under s3://${BACKUP_S3_BUCKET}/${BACKUP_S3_PREFIX}/"
        BACKUP_S3_KEY="$(aws s3api list-objects-v2 \
            --bucket "$BACKUP_S3_BUCKET" \
            --prefix "${BACKUP_S3_PREFIX}/" \
            --query 'reverse(sort_by(Contents[?contains(Key, `.dump`) && !contains(Key, `.sha256`)], &LastModified))[0].Key' \
            --output text \
            --region "$BACKUP_S3_REGION")"
        if [ "$BACKUP_S3_KEY" = "None" ] || [ -z "$BACKUP_S3_KEY" ]; then
            die "no backup objects found in S3"
        fi
    fi

    BACKUP_FILE="${RESTORE_TEMP_DIR}/$(basename "$BACKUP_S3_KEY")"
    log "Downloading s3://${BACKUP_S3_BUCKET}/${BACKUP_S3_KEY}"
    aws s3 cp "s3://${BACKUP_S3_BUCKET}/${BACKUP_S3_KEY}" "$BACKUP_FILE" \
        --region "$BACKUP_S3_REGION"
    # Best effort: fetch the checksum sidecar too, if one was uploaded.
    aws s3 cp "s3://${BACKUP_S3_BUCKET}/${BACKUP_S3_KEY}.sha256" \
        "${BACKUP_FILE}.sha256" --region "$BACKUP_S3_REGION" 2>/dev/null \
        || log "No checksum sidecar in S3; continuing without it"
fi

[ -f "$BACKUP_FILE" ] || die "backup file not found: ${BACKUP_FILE}"

# --- Verify checksum sidecar before touching the target ---
if [ -f "${BACKUP_FILE}.sha256" ]; then
    if command -v sha256sum >/dev/null 2>&1; then
        log "Verifying checksum: ${BACKUP_FILE}.sha256"
        (cd "$(dirname "$BACKUP_FILE")" \
            && sha256sum -c "$(basename "$BACKUP_FILE").sha256" >/dev/null) \
            || die "checksum verification failed; refusing to restore" 2
        log "Checksum OK."
    else
        log "WARNING: sha256sum not found; checksum sidecar not verified"
    fi
fi

# --- Verify the archive is readable before touching the target ---
log "Verifying archive integrity: ${BACKUP_FILE}"
pg_restore -l "$BACKUP_FILE" >/dev/null 2>&1 \
    || die "archive integrity check failed" 2

# --- Restore (the connection string itself is never logged) ---
if [ -n "$DATABASE_URL" ]; then
    restore_target="$DATABASE_URL"
else
    restore_target="$PGDATABASE"
fi
restore_opts=(-d "$restore_target" --no-owner --no-privileges -j "$RESTORE_JOBS" --verbose)
if [ "$RESTORE_CLEAN" = "true" ]; then
    log "Restoring with --clean --if-exists (destructive, confirmed)"
    restore_opts+=(--clean --if-exists)
fi

log "Starting restore from ${BACKUP_FILE}"
set +e
pg_restore "${restore_opts[@]}" "$BACKUP_FILE"
restore_rc=$?
set -e
# pg_restore returns 1 for non-fatal warnings; only >=2 is a hard failure.
if [ "$restore_rc" -ge 2 ]; then
    die "pg_restore failed with exit code ${restore_rc}" 2
elif [ "$restore_rc" -eq 1 ]; then
    log "pg_restore completed with warnings (exit 1); review output above"
fi

# --- Post-restore verification ---
if [ "$RESTORE_VERIFY" = "true" ]; then
    log "Verifying restore..."
    if ! command -v psql >/dev/null 2>&1; then
        log "WARNING: psql not found; skipping verification"
    else
        if [ -n "$DATABASE_URL" ]; then
            tables="$(psql "$DATABASE_URL" -tAc \
                "SELECT count(*) FROM information_schema.tables WHERE table_schema='public';")"
        else
            tables="$(psql -tAc \
                "SELECT count(*) FROM information_schema.tables WHERE table_schema='public';")"
        fi
        log "Restored public tables: ${tables}"
        if [ "$tables" -eq 0 ]; then
            die "verification failed: no tables found in public schema" 3
        fi
    fi
fi

log "Restore completed at $(date -u)"

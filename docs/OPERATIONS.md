# Operations Guide — Database Backup & Restore

Day-to-day operation of the PostgreSQL backup/restore tooling. For incident
response, recovery objectives, and playbooks, see
[`DISASTER_RECOVERY.md`](DISASTER_RECOVERY.md).

> **Honest scope:** this repository ships the scripts, the alert rules, and
> this runbook. It does **not** provision cloud infrastructure: there is no
> Terraform in this repo, and no S3 bucket, IAM role, lifecycle rule,
> Prometheus, or scheduler is created by merging code. An operator must
> create the bucket (ideally in a separate region/account), grant the backup
> host write-only access to it, schedule the cron job, and load
> `monitoring/alerts/backup-alerts.yml` into Prometheus.

## Components

| Piece | Path |
|---|---|
| Backup script | `scripts/backup_db.sh` |
| Restore script | `scripts/restore_backup.sh` |
| Restore rehearsal | `scripts/test_restore.sh` (+ `.github/workflows/backup_test.yml`, monthly) |
| In-process scheduler config | `backend/config/backup_config.go`, `backend/services/backup_service.go` |
| Backup alerts (example rules) | `monitoring/alerts/backup-alerts.yml` |
| DR plan / RTO / RPO | `docs/DISASTER_RECOVERY.md` |

## Configuration

Connection — set **one** of:

- `DATABASE_URL` — PostgreSQL connection string, or
- `PGDATABASE` plus `PGHOST` / `PGPORT` / `PGUSER` / `PGPASSWORD`
  (standard libpq variables; preferred when the password should stay out of
  a URL).

There is no default/fallback credential: with neither set, both scripts
exit non-zero instead of silently targeting a guessed database.

| Variable | Default | Purpose |
|---|---|---|
| `BACKUP_TEMP_DIR` | `backups/` | Local dump directory |
| `BACKUP_RETENTION_DAYS` | `30` | Local retention (dump + `.sha256` sidecar) |
| `BACKUP_S3_BUCKET` | _(unset)_ | If set, upload dump + checksum to S3; a missing `aws` CLI or failed upload then fails the job |
| `BACKUP_S3_REGION` | `us-east-1` | Bucket region |
| `BACKUP_S3_PREFIX` | `kor-assetforge/backups` | S3 key prefix |
| `BACKUP_VERIFY` | `true` | `pg_restore -l` integrity check after dumping |
| `BACKUP_METRICS_FILE` | _(unset)_ | node_exporter textfile updated on success (feeds the backup alerts) |
| `RESTORE_CLEAN` | `false` | Destructive restore (`--clean --if-exists`) |
| `RESTORE_CONFIRM` | _(unset)_ | Must be exactly `RESTORE` (or pass `--confirm-restore`) for a clean restore |
| `RESTORE_JOBS` | `4` | Parallel `pg_restore` workers |
| `RESTORE_VERIFY` | `true` | Post-restore public-table count check |

`scripts/backup_db.sh` also fills unset variables from `backend/.env`
(`KEY=VALUE` lines only; the file is parsed, never executed).

## Taking a backup

```bash
# Preview what would happen (no dump taken):
DATABASE_URL="postgresql://user:pass@db-host:5432/assetforge" \
  ./scripts/backup_db.sh --dry-run

# Real backup, local only:
DATABASE_URL="postgresql://user:pass@db-host:5432/assetforge" \
  BACKUP_TEMP_DIR=/var/backups/kor \
  ./scripts/backup_db.sh

# Real backup with off-site copy + success metric:
DATABASE_URL="postgresql://user:pass@db-host:5432/assetforge" \
  BACKUP_TEMP_DIR=/var/backups/kor \
  BACKUP_S3_BUCKET="kor-assetforge-backups" \
  BACKUP_METRICS_FILE=/var/lib/node_exporter/textfile_collector/kor_backup.prom \
  ./scripts/backup_db.sh
```

Each run writes `assetforge_YYYYMMDD_HHMMSS.dump` (custom format) and a
`.sha256` sidecar. A failed dump, failed integrity check, or failed S3
upload exits non-zero and leaves no file that looks like a usable backup
(the dump is written to `.partial` and only renamed after verification).

### Scheduling

Daily full backup at 03:00 UTC (**RPO 24h**):

```cron
0 3 * * * /path/to/kor-AssetForge/scripts/backup_db.sh >> /var/log/assetforge_backup.log 2>&1
```

Hourly dumps (**RPO 1h**, the target in `DISASTER_RECOVERY.md` §1 — weigh
the extra `pg_dump` load against database size, or use WAL archiving/PITR
instead, §7 of the DR plan):

```cron
0 * * * * /path/to/kor-AssetForge/scripts/backup_db.sh >> /var/log/assetforge_backup.log 2>&1
```

Whichever schedule is chosen, the staleness threshold in
`monitoring/alerts/backup-alerts.yml` must match it (26h daily / 2h hourly).

## Restoring

Always restore into a **scratch** database first and verify
(`DISASTER_RECOVERY.md` §4) before promoting or overwriting anything.

```bash
# Preview:
DATABASE_URL="postgresql://user:pass@restore-host:5432/assetforge" \
  BACKUP_FILE=/var/backups/kor/assetforge_20260101_030000.dump \
  ./scripts/restore_backup.sh --dry-run

# Restore a local dump (checksum sidecar verified first, if present):
DATABASE_URL="postgresql://user:pass@restore-host:5432/assetforge" \
  BACKUP_FILE=/var/backups/kor/assetforge_20260101_030000.dump \
  ./scripts/restore_backup.sh

# Restore the latest dump from S3:
DATABASE_URL="postgresql://user:pass@restore-host:5432/assetforge" \
  BACKUP_S3_BUCKET="kor-assetforge-backups" \
  ./scripts/restore_backup.sh
```

### Destructive (clean) restore

`RESTORE_CLEAN=true` drops existing objects before recreating them. The
script **refuses** to do this without an explicit, separate confirmation —
setting `RESTORE_CLEAN` alone is not enough:

```bash
DATABASE_URL="postgresql://user:pass@restore-host:5432/assetforge" \
  BACKUP_FILE=/var/backups/kor/assetforge_20260101_030000.dump \
  RESTORE_CLEAN=true RESTORE_CONFIRM=RESTORE \
  ./scripts/restore_backup.sh
# equivalently: ./scripts/restore_backup.sh --confirm-restore
```

## Monitoring

`monitoring/alerts/backup-alerts.yml` contains example Prometheus rules:
metric absent, backup stale (>26h by default), and backup size anomaly.
They read `kor_backup_last_success_timestamp_seconds` /
`kor_backup_last_size_bytes`, which `backup_db.sh` writes when
`BACKUP_METRICS_FILE` points at a node_exporter textfile-collector
directory. Loading the rules into Prometheus and paging a human are
operator steps, not something this repo deploys.

## Restore drills

- **Monthly (automated):** `.github/workflows/backup_test.yml` seeds a
  throwaway PostgreSQL, backs it up, restores into a scratch database via
  `scripts/test_restore.sh`, and compares table counts.
- **Quarterly (manual):** full DR drill per `DISASTER_RECOVERY.md` §8 —
  restore the latest production backup into an isolated environment, run
  the §4 checklist, record actual RPO/RTO and participants in the incident
  log. A backup that has never been restored is a hope, not a backup.

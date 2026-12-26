# kor-AssetForge API Reference

This document describes cross-cutting conventions for the kor-AssetForge REST
API, with a focus on pagination. For endpoint-specific details see the Swagger
UI served at `/swagger/index.html` and the [API Client SDK](API_CLIENT_SDK.md).

## Base URLs

| Version | Base path   | Status                      |
| ------- | ----------- | --------------------------- |
| v1      | `/api/v1`   | Deprecated (sunset 2026-12-31) |
| v2      | `/api/v2`   | Current                     |

See [API_MIGRATION_V1_TO_V2.md](API_MIGRATION_V1_TO_V2.md) for migration details.

## Authentication

Protected endpoints require a bearer token:

```
Authorization: Bearer <access_token>
```

## Request validation

State-changing requests (`POST`/`PUT`/`PATCH`) with a JSON body are
validated before the handler runs:

- A body that is present must be valid JSON and a JSON object or array.
  Malformed JSON, `null` and scalar bodies are rejected with `400`
  instead of reaching a handler as a zero-value struct.
- Auth endpoints (`/auth/register`, `/auth/login`, `/auth/refresh`,
  `/auth/verify-email`, `/auth/forgot-password`, `/auth/reset-password`)
  additionally validate required fields and formats: `email` must be a
  valid email address, `password` on register/reset must be at least 8
  characters, `username` 3-50 characters, and `stellar_address` on
  register must be a checksum-valid Stellar account address.
- Other endpoints keep their handler-level binding validation; new
  endpoints should declare `binding:"required,..."` tags (including the
  custom `stellar_address` and `asset_code` tags, where asset codes are
  1-12 alphanumeric characters) and be wired with the typed validation
  middleware.

Validation failures return `400` with per-field details:

```json
{
  "code": "validation_failed",
  "message": "Request validation failed",
  "status": 400,
  "errors": [
    { "field": "email", "tag": "email", "message": "email must be a valid email address" },
    { "field": "password", "tag": "required", "message": "password is required" }
  ]
}
```

## Pagination

List endpoints accept the following query parameters:

| Parameter   | Type | Default | Maximum | Description                         |
| ----------- | ---- | ------- | ------- | ----------------------------------- |
| `page`      | int  | `1`     | —       | 1-based page number.                |
| `limit`     | int  | **20** | **100** | Number of records per page.   |
| `page_size` | int  | **20** | **100** | Alias for `limit`. |

### Maximum page size

The API enforces a **global maximum page size of 100 records** (`MAX_PAGE_SIZE`).
This bound protects database and network resources from requests that would
return thousands of records in a single response.

Behaviour:

- A missing `limit`/`page_size` is allowed; the endpoint applies its own default.
- A requested page size of **100 or fewer** is honoured (subject to the
  endpoint default when no value is supplied).
- A requested page size **greater than 100** is rejected with
  **HTTP 400 Bad Request** before the handler runs.
- A malformed (non-numeric) value is left to the handler's default.

Example rejection:

```http
GET /api/v1/assets?limit=5000 HTTP/1.1
```

```json
{
  "error": "requested page size exceeds the maximum allowed",
  "param": "limit",
  "max": 100,
  "message": "reduce limit/page_size to 100 or fewer"
}
```

### Enforcement

Page-size limits are enforced in two layers:

1. **Pagination middleware** (`backend/middleware/pagination.go`) runs globally
   and returns `400` for any request whose `limit`/`page_size` exceeds
   `MAX_PAGE_SIZE`.
2. **Handler-level clamping** (`utils.ClampPageSize`, `handlers.clampPageLimit`)
   caps values defensively so a handler can never issue an unbounded query even
   if the middleware is bypassed.

The shared bound is defined once in `backend/constants/constants.go`.

### Paginated response envelope

Handlers that use the shared pagination helper (`utils.Paginate`) return:

```json
{
  "limit": 20,
  "page": 1,
  "total": 128,
  "total_count": 128,
  "total_pages": 7,
  "has_next": true,
  "has_prev": false,
  "links": {
    "self": "/api/v1/assets?page=1&limit=20",
    "first": "/api/v1/assets?page=1&limit=20",
    "next": "/api/v1/assets?page=2&limit=20",
    "last": "/api/v1/assets?page=7&limit=20"
  },
  "data": []
}
```

For example, `GET /api/v1/assets?page=2&limit=20` returns the second page.
The response also includes a standards-compliant `Link` header containing
`rel="next"` and `rel="prev"` URLs when those pages exist. Filter parameters
are preserved in generated links. Marketplace listings are available at
`GET /api/v1/marketplace/listings` and use the same envelope.

A standard `Link` response header is also emitted with `self`, `first`, `last`
(and `prev`/`next` where applicable) relations.

### Error format

Errors are returned as JSON with an `error` field:

```json
{ "error": "requested page size exceeds the maximum allowed" }
```

Some endpoints use a richer envelope; see the endpoint's Swagger definition.

## Search

`GET /api/v1/search/assets` runs a full-text search over assets. It uses
Elasticsearch when `ELASTICSEARCH_URL` is reachable and falls back to
PostgreSQL otherwise, with the same parameters and response shape.

| Parameter | Description |
|---|---|
| `q` | Search text, matched against name, symbol, description and type. Results are relevance-ranked when set. |
| `asset_type` | Asset type, repeatable (`asset_type=real_estate&asset_type=energy`). |
| `owner` | Exact owner Stellar address. |
| `min_price`, `max_price` | Price per unit in stroops, matched against active listings. |
| `location`, `category`, `tag` | Repeatable exact filters. |
| `verified` | `true` or `false`. |
| `created_from`, `created_to` | `YYYY-MM-DD`, inclusive. |
| `metadata.<field>` | Exact custom metadata match, up to 10. |
| `sort_by` | `name`, `created_at`, `total_supply` or `fractions`. Defaults to relevance when `q` is set. |
| `order` | `asc` or `desc`. |
| `page`, `limit` | Pagination, see above. |

```
GET /api/v1/search/assets?q=solar&asset_type=energy&owner=GABC...&min_price=100&page=1&limit=20
```

Response: `{ "total", "page", "limit", "assets": [...], "facets": {...}, "took_ms" }`.
Invalid filters (negative prices, `min_price > max_price`, unknown `sort_by`)
return `400`.

Assets are indexed when they are created, when their metadata changes or is
reverted, and when metadata is made immutable. Indexing runs in the background
and never fails the write. Related endpoints: `/search/suggestions`,
`/search/autocomplete`, `/search/facets`.

## Rate limiting

Most endpoints are rate limited. When a limit is exceeded the API responds with
`429 Too Many Requests` and a `Retry-After` header.

## Support

For API support, open an issue at
<https://github.com/parkerwinner/kor-AssetForge/issues> or email
`api-support@assetforge.example`.

# Stellar / Soroban Integration

This document describes how the AssetForge backend integrates with the Stellar
network and Soroban smart contracts, with a focus on contract invocation.

## Overview

The backend talks to two Stellar services:

| Service        | Client type                            | Used for                                     |
| -------------- | -------------------------------------- | -------------------------------------------- |
| Horizon        | `github.com/stellar/go/clients/horizonclient` | Account balances, ledger data                |
| Soroban RPC    | `github.com/stellar/go/clients/rpcclient`     | Contract simulation, submission, status      |

Both are wrapped by `utils.StellarClient` (`backend/utils/stellar_utils.go`).

## Configuration

Set the following environment variables (see `backend/.env.example`):

| Variable                   | Required | Description                                                        |
| -------------------------- | -------- | ------------------------------------------------------------------ |
| `STELLAR_NETWORK`          | no       | `testnet` (default) or `public`.                                   |
| `STELLAR_HORIZON_URL`      | no       | Horizon endpoint. Defaults to the public testnet client.           |
| `STELLAR_SOROBAN_RPC_URL`  | no       | Soroban RPC endpoint. Defaults to a public endpoint per network.   |
| `STELLAR_SIGNER_SECRET`    | yes\*    | `S...` secret key used to sign invocation transactions.            |

\* Required only to invoke contracts. Read-only operations (balances,
validation) work without it.

> **Security:** `STELLAR_SIGNER_SECRET` must be provided through a secret
> manager. Never commit it to source control.

## Invoking a contract

```go
client, err := config.InitStellarClient()
if err != nil {
    return err
}

params := []interface{}{
    "AssetForge",   // string  -> ScvString
    "AXN",          // string  -> ScvString
    int64(1000000), // int64   -> ScvI64
}

txHash, err := client.InvokeContract(contractID, "mint", params)
if err != nil {
    log.Fatalf("contract invocation failed: %v", err)
}
log.Printf("contract invoked in transaction %s", txHash)
```

`InvokeContract` executes the following pipeline:

1. Build an `InvokeHostFunction` operation with the `invokeContract` host
   function, encoding the arguments as `xdr.ScVal`s.
2. Load the signer account (sequence number) from Soroban RPC.
3. Simulate the transaction via `simulateTransaction` to obtain the ledger
   footprint, resource fee and any recorded authorization entries.
4. Rebuild the transaction with the simulated `SorobanTransactionData`,
   authorization entries and resource fee.
5. Sign the transaction with the configured signer key.
6. Submit with `sendTransaction` and poll `getTransaction` until the
   transaction reaches `SUCCESS` (or `FAILED`).

If the caller already has a `context.Context`, use
`InvokeContractContext(ctx, ...)` to control cancellation and deadlines.

### Supported parameter types

| Go type    | Soroban type |
| ---------- | ------------ |
| `string`   | `ScvString`  |
| `bool`     | `ScvBool`    |
| `int`      | `ScvI64`     |
| `int64`    | `ScvI64`     |
| `uint32`   | `ScvU32`     |
| `uint64`   | `ScvU64`     |

Support for additional types (addresses, vectors, maps, `i128`/`u128`) can be
added in `toScVal`.

## Error handling

`InvokeContract` returns a descriptive error at each stage:

- `soroban RPC client is not configured`
- `stellar signer key is not configured (set STELLAR_SIGNER_SECRET)`
- `invalid contract ID "..."`
- `unsupported contract parameter type`
- `failed to simulate transaction` / `contract simulation failed: ...`
- `contract requires ledger entry restoration before invocation`
- `transaction rejected: ...`
- `transaction <hash> failed on-chain`
- `timed out waiting for transaction <hash>`

Callers should treat a timeout as an **unknown** transaction state and reconcile
using the returned transaction hash rather than blindly retrying (contract
invocations may not be idempotent).

## Horizon retry and circuit breaker

Horizon calls can fail transiently (deploys, load-balancer resets, brief
outages). `config.InitStellarClient` installs a retrying HTTP transport on the
Horizon client (`backend/services/stellar/client.go`, `retry.go`), so every
`horizonclient` call gets the same policy with no changes at call sites.

### Policy

| Failure                                   | Retried? | Notes                                                 |
| ----------------------------------------- | -------- | ----------------------------------------------------- |
| `5xx` (500, 502, 503, 504, ...)           | yes      | `501 Not Implemented` is permanent and not retried. A `Retry-After` header raises that wait, capped at `HORIZON_RETRY_MAX_BACKOFF`. |
| Network timeout / connection reset/refused | yes      | Per-attempt timeout is `HORIZON_REQUEST_TIMEOUT`.     |
| `4xx` (400, 404, 429, ...)                | **no**   | Client errors are permanent; returned immediately.    |
| Caller context canceled / deadline        | no       | Backoff waits are interrupted immediately.            |
| Circuit breaker open                      | no       | Fails fast with `stellar.ErrCircuitOpen`.             |

Retries use exponential backoff from `cenkalti/backoff/v5` without jitter:
with the defaults a request is attempted up to **4 times** (1 attempt +
3 retries) with waits of **1s, 2s, 4s**. Request bodies (e.g. transaction
submission) are replayed on retry; Stellar transactions are idempotent by hash,
so resubmitting a signed envelope cannot apply it twice. When retries are
exhausted on a 5xx, the last Horizon response is returned unchanged so
`horizonclient` still surfaces the Horizon problem document.

> `429 Too Many Requests` is deliberately not retried: retrying a rate-limited
> client within seconds makes the rate limiting worse. Callers that hit 429
> should slow down (or use a dedicated Horizon instance).

### Circuit breaker

Each failed attempt (5xx or network error) counts toward the breaker; any
response below 500 resets it. After `HORIZON_CB_THRESHOLD` consecutive failures
the breaker **opens** and requests fail immediately with `ErrCircuitOpen` -
including retries already in progress - so a Horizon outage does not turn into
a retry storm. After `HORIZON_CB_COOLDOWN` one probe request is let through
(**half-open**): success closes the breaker, failure re-opens it.

### Configuration

| Variable                    | Default | Description                                         |
| --------------------------- | ------- | --------------------------------------------------- |
| `HORIZON_MAX_RETRIES`       | `3`     | Retries after the first attempt (`0` disables).     |
| `HORIZON_RETRY_BACKOFF`     | `1s`    | First backoff; doubles on each retry.               |
| `HORIZON_RETRY_MAX_BACKOFF` | `30s`   | Cap for a single backoff.                           |
| `HORIZON_REQUEST_TIMEOUT`   | `10s`   | Per-attempt wait for response headers.              |
| `HORIZON_CB_THRESHOLD`      | `5`     | Consecutive failed attempts that open the breaker.  |
| `HORIZON_CB_COOLDOWN`       | `30s`   | Time the breaker stays open before probing.         |

### Logging and metrics

Every retry logs a `retrying horizon request` warning with `method`, `host`,
`path`, `attempt`, `max_attempts`, `reason`, `backoff` and the error; exhausted
retries log `horizon request failed after retries` at error level; breaker
transitions log `horizon circuit breaker state changed`.

Prometheus metrics (on `/metrics`, defined in `backend/metrics/stellar_metrics.go`):

| Metric                                                 | Labels     | Meaning                                                   |
| ------------------------------------------------------ | ---------- | --------------------------------------------------------- |
| `stellar_horizon_requests_total`                       | `outcome`  | Final outcome: `success`, `client_error`, `server_error`, `network_error`, `circuit_open`, `canceled`. |
| `stellar_horizon_retries_total`                        | `reason`   | Retry attempts (`server_error`, `network_error`).         |
| `stellar_horizon_retries_exhausted_total`              | `reason`   | Requests still failing after all retries.                 |
| `stellar_horizon_circuit_breaker_state`                | -          | `0` closed, `1` half-open, `2` open.                      |
| `stellar_horizon_circuit_breaker_transitions_total`    | `to_state` | Breaker state changes.                                    |

Alerts: `monitoring/alerts/stellar_horizon.yml` (`HorizonCircuitBreakerOpen`,
`HorizonRetryRateHigh`, `HorizonRetriesExhausted`).

### Testing

`backend/services/stellar/retry_test.go` simulates Horizon failures with
`httptest` servers: 5xx-then-success, exhausted retries, 4xx/429 not retried,
response-header timeouts, connection refused, body replay, caller
cancellation during backoff, breaker tripping mid-retry, half-open
recovery, and `Retry-After` on 503 (parse, raise-and-cap, honoured wait). Run with `go test -race ./services/stellar/`.

## Testing

`backend/utils/stellar_utils_test.go` unit tests the pipeline with a fake
`SorobanRPC` implementation, covering:

- contract ID decoding (valid and invalid)
- parameter type encoding
- missing signer / RPC configuration
- simulation errors
- successful submission and on-chain failure

Because the fake never leaves the process, no network access or funded account
is required in CI. Integration tests against testnet should be run separately
with a funded `STELLAR_SIGNER_SECRET`, and must not run on every PR.

## References

- [Soroban RPC API](https://developers.stellar.org/docs/data/rpc/api-reference)
- [Stellar Go SDK](https://github.com/stellar/go)

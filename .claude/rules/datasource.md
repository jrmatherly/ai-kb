---
paths:
  - "internal/datasource/**"
  - "internal/application/service/datasource_*.go"
---

# Data source connectors

- Connector errors (`internal/datasource/connector/*`) are classified by sentinels, never by message text: `connectorError` in `internal/application/service/datasource_service.go` maps `datasource.ErrPermissionDenied`, `ErrInvalidCredentials`, `ErrResourceNotFound` and `ErrInvalidConfig` to `details.code` and to 400 (other failures 502). A connector with a typed API error gives it an `Is(target)` that maps its own status and codes to those sentinels. The service imports no connector package.
- Feishu: `core.APIError.Is` classifies with the `feishuPermissionCodes`, `feishuCredentialCodes` and `feishuNotFoundCodes` tables in `feishu/core/client.go`; the token endpoint returns an `*APIError` too, so 10005, 10015 and 99991543 are credentials, 10014 is permission, and any other token code (10012, 10013 included) is an upstream error. `APIError.Error()` names status, code and msg, never the body (it is logged where the response is read).
- Feishu's sync item reasons (`feishuFailure`, `feishu/core/shared.go`) use the same sentinels plus `APIError.Status` and `Code` (rate limits and 5xx are `*APIError`s too) and `exportJobError` (export `job_status`); 99991663 ("tenant token invalid") makes `DoRequest` and `downloadRawBytes` drop the cached token (`invalidateToken`) and retry once; a repeat counts as auth there but stays out of `APIError.Is`, because it also means "endpoint rejects tenant tokens"; a new Feishu code goes into the tables only once its official error page confirms its meaning.
- A sync item reason code (`error_reason_code`, rendered as `datasource.syncError.<code>`) comes from its emitter's `SyncReasonTexts` table or `types.SyncReasonCodes`; `internal/datasource/syncreason/parity_test.go` fails when those tables and `en-US.ts` disagree, in either direction.
- Stored credentials are dropped when a connector's server address changes. A connector that keeps its address in `Settings` needs a case in `credentialServers` (`internal/types/datasource.go`), or the new address receives them.

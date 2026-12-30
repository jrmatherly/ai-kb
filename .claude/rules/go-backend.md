---
paths:
  - "internal/**/*.go"
  - "cmd/**/*.go"
---

# Go backend

- Layers: `internal/router` registers routes, `internal/handler` binds and validates the request, `internal/application/service` holds business logic, `internal/application/repository` talks to the database, `internal/types` holds the models. Keep logic out of handlers.
- HTTP status comes from the error type. `internal/middleware/error_handler.go` turns an `*apperrors.AppError` into its `HTTPCode` and anything else into a 500. The body is `errors.ErrorResponse` (`{"success": false, "error": {...}}`). Every 500 is scrubbed to a fixed message plus `request_id` (the cause is logged), and a 502 or 503 message reaches the client as written, so never put a secret in one. So a service that returns `fmt.Errorf` for a caller mistake ships an opaque 500 where the API promises a 400 or 404. Return `apperrors.NewBadRequestError`, `NewNotFoundError`, `NewValidationError` and friends (`internal/errors/errors.go`) for client-caused failures, and `NewBadGatewayError` (502, code 1011, cause kept) when an upstream the user configured fails. `AppError` has no `Unwrap`: convert sentinels to AppErrors at the service's exported edge, not deeper.
- Formatting is gofumpt plus gofmt, lines at most 120 (`.golangci.yml`).
- Changing a handler's swagger annotations means regenerating `docs/` with `make docs`; `docs/swagger_contract_test.go` checks it.
- Go modules: `github.com/jrmatherly/ai-kb` (root), `.../cli` and `.../client` (their own modules; cli replaces client with `../client`).

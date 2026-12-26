-- The authorization server that issued each MCP OAuth client and token, and where that server takes token requests.
-- NULL for rows saved before this migration.
ALTER TABLE mcp_oauth_clients ADD COLUMN IF NOT EXISTS issuer TEXT;
ALTER TABLE mcp_oauth_clients ADD COLUMN IF NOT EXISTS token_endpoint TEXT;
ALTER TABLE mcp_oauth_tokens ADD COLUMN IF NOT EXISTS issuer TEXT;
ALTER TABLE mcp_oauth_tokens ADD COLUMN IF NOT EXISTS token_endpoint TEXT;

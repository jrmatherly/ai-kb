-- Mirrors versioned migration 000119: the authorization server that issued each MCP OAuth client and token, and where
-- that server takes token requests.
ALTER TABLE mcp_oauth_clients ADD COLUMN issuer TEXT;
ALTER TABLE mcp_oauth_clients ADD COLUMN token_endpoint TEXT;
ALTER TABLE mcp_oauth_tokens ADD COLUMN issuer TEXT;
ALTER TABLE mcp_oauth_tokens ADD COLUMN token_endpoint TEXT;

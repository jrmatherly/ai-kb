-- Mirrors versioned migration 000120: the MCP service URL that each token was issued for.
ALTER TABLE mcp_oauth_tokens ADD COLUMN service_url TEXT;
UPDATE mcp_oauth_tokens SET service_url = (SELECT url FROM mcp_services WHERE id = mcp_oauth_tokens.service_id);

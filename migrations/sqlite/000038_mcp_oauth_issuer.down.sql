ALTER TABLE mcp_oauth_tokens DROP COLUMN token_endpoint;
ALTER TABLE mcp_oauth_tokens DROP COLUMN issuer;
ALTER TABLE mcp_oauth_clients DROP COLUMN token_endpoint;
ALTER TABLE mcp_oauth_clients DROP COLUMN issuer;

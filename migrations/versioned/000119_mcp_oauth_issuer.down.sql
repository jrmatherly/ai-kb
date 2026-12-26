ALTER TABLE mcp_oauth_tokens DROP COLUMN IF EXISTS token_endpoint;
ALTER TABLE mcp_oauth_tokens DROP COLUMN IF EXISTS issuer;
ALTER TABLE mcp_oauth_clients DROP COLUMN IF EXISTS token_endpoint;
ALTER TABLE mcp_oauth_clients DROP COLUMN IF EXISTS issuer;

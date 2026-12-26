-- The MCP service URL that each token was issued for. A token whose URL is not the service's current one is not used.
ALTER TABLE mcp_oauth_tokens ADD COLUMN IF NOT EXISTS service_url TEXT;
-- Tokens from before were already sent to the service's current URL, so they keep working there.
UPDATE mcp_oauth_tokens AS t SET service_url = s.url
FROM mcp_services AS s
WHERE s.id = t.service_id AND t.service_url IS NULL;

package mcp

import (
	"context"
	"errors"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jrmatherly/ai-kb/internal/types"
	"github.com/jrmatherly/ai-kb/internal/utils"
)

func TestServerForLogDropsPathAndQuery(t *testing.T) {
	require.Equal(t, "https://mcp.example:8443",
		serverForLog("https://user:pass@mcp.example:8443/key-in-path?key=secret"))
	require.NotContains(t, serverForLog("http://[::1?key=secret"), "secret")
}

func TestClientErrorsHideTheServiceURL(t *testing.T) {
	utils.SetSSRFWhitelistFromRaw("127.0.0.1")
	t.Cleanup(utils.ResetSSRFWhitelistForTest)
	for _, transportType := range []types.MCPTransportType{types.MCPTransportSSE, types.MCPTransportHTTPStreamable} {
		t.Run(string(transportType), func(t *testing.T) {
			serviceURL := "http://127.0.0.1:1/path-secret?key=query-secret"
			service := &types.MCPService{URL: &serviceURL, TransportType: transportType}
			c, err := NewMCPClient(&ClientConfig{Service: service})
			require.NoError(t, err)
			if err = c.Connect(context.Background()); err == nil {
				_, err = c.Initialize(context.Background())
			}
			require.ErrorContains(t, err, "http://127.0.0.1:1")
			require.NotContains(t, err.Error(), "secret")
			var urlErr *url.Error
			require.True(t, errors.As(err, &urlErr), "the chain stays")
		})
	}
}

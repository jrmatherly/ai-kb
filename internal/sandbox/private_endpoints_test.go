package sandbox

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jrmatherly/ai-kb/internal/types"
)

// allowPrivateEndpoints sets the deployment switch for one test.
func allowPrivateEndpoints(t *testing.T, value string) {
	t.Helper()
	ClearPrivateEndpointsOverride()
	t.Cleanup(ClearPrivateEndpointsOverride)
	t.Setenv(PrivateEndpointsEnv, value)
}

func TestResolveEffectiveConfigNeedsDeploymentOptInForPrivateEndpoints(t *testing.T) {
	cfg := func(url string, private bool) *types.TenantSandboxConfig {
		return &types.TenantSandboxConfig{
			SandboxType:           "e2b",
			AllowPrivateEndpoints: private,
			E2B: &types.E2BSandboxConfig{
				APIURL: url, SandboxDomain: "sandbox.example.com", APIKey: "key", TemplateID: "tpl",
			},
		}
	}
	const private, public = "http://10.0.0.5:3000", "http://93.184.216.34"

	allowPrivateEndpoints(t, "")
	_, err := ResolveEffectiveConfig(cfg(private, true), DefaultConfig())
	require.ErrorIs(t, err, ErrPrivateEndpointsDisabled)
	require.ErrorIs(t, err, ErrUnsafeOutboundURL)
	_, err = ResolveEffectiveConfig(cfg(public, false), DefaultConfig())
	require.NoError(t, err)

	t.Setenv(PrivateEndpointsEnv, "true")
	_, err = ResolveEffectiveConfig(cfg(private, true), DefaultConfig())
	require.NoError(t, err)
	_, err = ResolveEffectiveConfig(cfg(private, false), DefaultConfig())
	require.ErrorIs(t, err, ErrUnsafeOutboundURL, "the workspace must still opt in itself")

	SetPrivateEndpointsAllowed(false)
	_, err = ResolveEffectiveConfig(cfg(private, true), DefaultConfig())
	require.ErrorIs(t, err, ErrPrivateEndpointsDisabled, "a stored setting wins over the env")
}

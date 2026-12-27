package sandbox

import (
	"fmt"
	"sync/atomic"

	"github.com/jrmatherly/ai-kb/internal/envlist"
	"github.com/jrmatherly/ai-kb/internal/types"
)

// PrivateEndpointsEnv is the process-level fallback for
// PrivateEndpointsSettingKey, read while no system_settings row is stored.
const PrivateEndpointsEnv = "AIKB_SANDBOX_ALLOW_PRIVATE_ENDPOINTS"

// PrivateEndpointsSettingKey is the system_settings registry key.
const PrivateEndpointsSettingKey = "sandbox.allow_private_endpoints"

// ErrPrivateEndpointsDisabled wraps ErrUnsafeOutboundURL, so callers that
// already refuse an unsafe address refuse this too.
var ErrPrivateEndpointsDisabled = fmt.Errorf(
	"%w: private sandbox endpoints are disabled on this deployment; a system administrator can allow them in "+
		"System Settings or with %s=true",
	ErrUnsafeOutboundURL, PrivateEndpointsEnv,
)

// privateEndpointsOverride is nil until SystemSettingService pushes a value.
var privateEndpointsOverride atomic.Pointer[bool]

// SetPrivateEndpointsAllowed records the resolved value (DB > env > false).
func SetPrivateEndpointsAllowed(allowed bool) {
	privateEndpointsOverride.Store(&allowed)
}

// ClearPrivateEndpointsOverride restores env-only resolution, for tests.
func ClearPrivateEndpointsOverride() {
	privateEndpointsOverride.Store(nil)
}

// PrivateEndpointsAllowed reports whether workspace configs may opt in to
// private addresses. Every user who registers owns a workspace, so the
// workspace option alone would open this server's network to them.
func PrivateEndpointsAllowed() bool {
	if p := privateEndpointsOverride.Load(); p != nil {
		return *p
	}
	return envlist.Bool(PrivateEndpointsEnv)
}

func ensurePrivateEndpointsAllowed(cfg *types.TenantSandboxConfig) error {
	if cfg == nil || !cfg.AllowPrivateEndpoints || PrivateEndpointsAllowed() {
		return nil
	}
	return ErrPrivateEndpointsDisabled
}

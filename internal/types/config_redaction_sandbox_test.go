package types

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSandboxConfigValueEncryptsInjectedHeaderSecrets(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", "0123456789abcdef0123456789abcdef")

	cfg := &TenantSandboxConfig{
		SandboxType: "cube",
		Network: &SandboxNetworkPolicy{
			CubeRules: []CubeEgressRule{{
				Name:   "allow-api",
				Host:   "api.example.com",
				Inject: []CubeHeaderInject{{Header: "Authorization", Secret: "cube-secret"}},
			}},
			E2BHostRules: []E2BHostRule{{
				Host:    "api.example.com",
				Headers: map[string]string{"X-Key": "e2b-secret"},
			}},
		},
	}

	raw, err := cfg.Value()
	require.NoError(t, err)
	encoded := string(raw.([]byte))
	require.NotContains(t, encoded, "cube-secret")
	require.NotContains(t, encoded, "e2b-secret")
	// Header names stay readable, same rationale as EnvVars keys.
	require.Contains(t, encoded, "Authorization")
	require.Contains(t, encoded, "X-Key")

	var loaded TenantSandboxConfig
	require.NoError(t, loaded.Scan(raw.([]byte)))
	require.Equal(t, "cube-secret", loaded.Network.CubeRules[0].Inject[0].Secret)
	require.Equal(t, "e2b-secret", loaded.Network.E2BHostRules[0].Headers["X-Key"])
}

func TestSandboxConfigForResponseMasksSecrets(t *testing.T) {
	cfg := &TenantSandboxConfig{
		SandboxType: "e2b",
		E2B:         &E2BSandboxConfig{APIKey: "e2b-secret", APIURL: "https://api.e2b.dev"},
		Cube:        &CubeSandboxConfig{APIKey: "cube-secret", APIURL: "http://cube"},
		EnvVars:     map[string]string{"HF_TOKEN": "hf-secret"},
	}

	out := SandboxConfigForResponse(cfg, true)

	require.Equal(t, RedactedSecretPlaceholder, out.E2B.APIKey)
	require.Equal(t, RedactedSecretPlaceholder, out.Cube.APIKey)
	require.Equal(t, RedactedSecretPlaceholder, out.EnvVars["HF_TOKEN"])
	// Non-secret fields stay visible.
	require.Equal(t, "https://api.e2b.dev", out.E2B.APIURL)
	require.Equal(t, "e2b", out.SandboxType)
	// Original must be untouched.
	require.Equal(t, "e2b-secret", cfg.E2B.APIKey)
	require.Equal(t, "hf-secret", cfg.EnvVars["HF_TOKEN"])
}

func TestSandboxConfigForResponseMasksInjectedHeaderSecrets(t *testing.T) {
	cfg := &TenantSandboxConfig{
		Network: &SandboxNetworkPolicy{
			CubeRules: []CubeEgressRule{{
				Name:   "allow-api",
				Host:   "api.example.com",
				Inject: []CubeHeaderInject{{Header: "Authorization", Secret: "cube-secret"}},
			}},
			E2BHostRules: []E2BHostRule{{
				Host:    "api.example.com",
				Headers: map[string]string{"X-Key": "e2b-secret", "X-Empty": ""},
			}},
		},
	}

	out := SandboxConfigForResponse(cfg, true)

	require.Equal(t, RedactedSecretPlaceholder, out.Network.CubeRules[0].Inject[0].Secret)
	require.Equal(t, RedactedSecretPlaceholder, out.Network.E2BHostRules[0].Headers["X-Key"])
	require.Empty(t, out.Network.E2BHostRules[0].Headers["X-Empty"],
		"an unset header value must not become a placeholder")
	require.Equal(t, "cube-secret", cfg.Network.CubeRules[0].Inject[0].Secret,
		"masking must not mutate the stored config")
}

func TestSandboxConfigForResponseSkipsMaskingWhenDisabled(t *testing.T) {
	cfg := &TenantSandboxConfig{E2B: &E2BSandboxConfig{APIKey: "e2b-secret"}}

	out := SandboxConfigForResponse(cfg, false)

	require.Equal(t, "e2b-secret", out.E2B.APIKey)
}

func TestSandboxConfigForResponseEmptySecretStaysEmpty(t *testing.T) {
	cfg := &TenantSandboxConfig{E2B: &E2BSandboxConfig{APIKey: ""}}

	out := SandboxConfigForResponse(cfg, true)

	require.Empty(t, out.E2B.APIKey, "an unset secret must not become a placeholder")
}

func TestSandboxConfigForResponseNil(t *testing.T) {
	require.Nil(t, SandboxConfigForResponse(nil, true))
}

func TestMergeSandboxConfigForUpdatePreservesRedactedSecrets(t *testing.T) {
	existing := &TenantSandboxConfig{
		E2B:     &E2BSandboxConfig{APIKey: "old-e2b"},
		Cube:    &CubeSandboxConfig{APIKey: "old-cube"},
		EnvVars: map[string]string{"HF_TOKEN": "old-hf", "GONE": "old-gone"},
	}
	incoming := &TenantSandboxConfig{
		E2B:     &E2BSandboxConfig{APIKey: RedactedSecretPlaceholder}, // untouched by user
		Cube:    &CubeSandboxConfig{APIKey: "new-cube"},               // user typed a new key
		EnvVars: map[string]string{"HF_TOKEN": RedactedSecretPlaceholder},
	}

	out := mustMergeSandbox(t, incoming, existing)

	require.Equal(t, "old-e2b", out.E2B.APIKey, "placeholder must resolve to the stored secret")
	require.Equal(t, "new-cube", out.Cube.APIKey, "an explicitly typed secret must win")
	require.Equal(t, "old-hf", out.EnvVars["HF_TOKEN"])
	require.NotContains(t, out.EnvVars, "GONE", "env vars removed by the user must not resurrect")
}

func TestMergeSandboxConfigForUpdatePreservesInjectedHeaderSecrets(t *testing.T) {
	existing := &TenantSandboxConfig{
		Network: &SandboxNetworkPolicy{
			CubeRules: []CubeEgressRule{{
				Name: "allow-api",
				Inject: []CubeHeaderInject{
					{Header: "Authorization", Secret: "old-auth"},
					{Header: "X-Trace", Secret: "old-trace"},
				},
			}},
			E2BHostRules: []E2BHostRule{{
				Host:    "api.example.com",
				Headers: map[string]string{"X-Key": "old-key", "X-Other": "old-other"},
			}},
		},
	}
	incoming := &TenantSandboxConfig{
		Network: &SandboxNetworkPolicy{
			CubeRules: []CubeEgressRule{{
				Name: "allow-api",
				Inject: []CubeHeaderInject{
					{Header: "Authorization", Secret: RedactedSecretPlaceholder}, // untouched
					{Header: "X-Trace", Secret: "new-trace"},                     // retyped
				},
			}},
			E2BHostRules: []E2BHostRule{{
				Host:    "api.example.com",
				Headers: map[string]string{"X-Key": RedactedSecretPlaceholder},
			}},
		},
	}

	out := mustMergeSandbox(t, incoming, existing)

	require.Equal(t, "old-auth", out.Network.CubeRules[0].Inject[0].Secret)
	require.Equal(t, "new-trace", out.Network.CubeRules[0].Inject[1].Secret)
	require.Equal(t, "old-key", out.Network.E2BHostRules[0].Headers["X-Key"])
	// A header the admin deleted must actually go, not be restored.
	require.NotContains(t, out.Network.E2BHostRules[0].Headers, "X-Other")
}

func TestMergeSandboxConfigForUpdateMatchesInjectedHeadersCaseInsensitively(t *testing.T) {
	existing := &TenantSandboxConfig{
		Network: &SandboxNetworkPolicy{
			CubeRules: []CubeEgressRule{{
				Name:   "Allow-API",
				Inject: []CubeHeaderInject{{Header: "Authorization", Secret: "old-auth"}},
			}},
			E2BHostRules: []E2BHostRule{{
				Host:    "API.example.com",
				Headers: map[string]string{"X-Key": "old-key"},
			}},
		},
	}
	incoming := &TenantSandboxConfig{
		Network: &SandboxNetworkPolicy{
			CubeRules: []CubeEgressRule{{
				Name:   "allow-api",
				Inject: []CubeHeaderInject{{Header: "authorization", Secret: RedactedSecretPlaceholder}},
			}},
			E2BHostRules: []E2BHostRule{{
				Host:    " api.example.com ",
				Headers: map[string]string{"x-key": RedactedSecretPlaceholder},
			}},
		},
	}

	out := mustMergeSandbox(t, incoming, existing)

	require.Equal(t, "old-auth", out.Network.CubeRules[0].Inject[0].Secret,
		"HTTP header case and rule-name case must not drop the stored secret")
	require.Equal(t, "old-key", out.Network.E2BHostRules[0].Headers["x-key"],
		"host whitespace and header case must not drop the stored secret")
}

func TestMergeSandboxConfigForUpdateClearsPublicInbound(t *testing.T) {
	incoming := &TenantSandboxConfig{
		Network: &SandboxNetworkPolicy{AllowPublicInbound: true, AllowOut: []string{"1.1.1.1"}},
	}

	out := mustMergeSandbox(t, incoming, nil)

	require.NotNil(t, out.Network)
	require.False(t, out.Network.AllowPublicInbound,
		"inbound cannot be opened from a saved payload; the field is accepted then cleared")
	require.Equal(t, []string{"1.1.1.1"}, out.Network.AllowOut)
}

func TestMergeSandboxConfigForUpdateDropsNetworkWhenIncomingOmitsIt(t *testing.T) {
	existing := &TenantSandboxConfig{
		Network: &SandboxNetworkPolicy{DenyEgressByDefault: true},
	}

	out := mustMergeSandbox(t, &TenantSandboxConfig{}, existing)

	require.Nil(t, out.Network,
		"network is an editor-owned field: omitting it must clear it, unlike SkillImage")
}

func TestMergeSandboxConfigForUpdateHandlesNilExisting(t *testing.T) {
	incoming := &TenantSandboxConfig{E2B: &E2BSandboxConfig{APIKey: RedactedSecretPlaceholder}}

	_, err := MergeSandboxConfigForUpdate(incoming, nil)

	require.Error(t, err, "a placeholder with no stored value is not a key")
}

func TestMergeSandboxConfigForUpdateNilIncoming(t *testing.T) {
	require.Nil(t, mustMergeSandbox(t, nil, &TenantSandboxConfig{}))
}

func TestMergeSandboxConfigForUpdatePreservesDesktopEnabled(t *testing.T) {
	incoming := &TenantSandboxConfig{SandboxType: "cube", DesktopEnabled: true}
	existing := &TenantSandboxConfig{SandboxType: "cube"}
	merged := mustMergeSandbox(t, incoming, existing)
	require.True(t, merged.DesktopEnabled)
}

func TestMergeSandboxConfigForUpdateClearsDesktopEnabled(t *testing.T) {
	incoming := &TenantSandboxConfig{SandboxType: "cube", DesktopEnabled: false}
	existing := &TenantSandboxConfig{SandboxType: "cube", DesktopEnabled: true}
	merged := mustMergeSandbox(t, incoming, existing)
	require.False(t, merged.DesktopEnabled,
		"selecting the CLI template must persist desktop_enabled=false, not keep a stale true")
}

func TestMergeSandboxConfigForUpdatePreservesSkillImage(t *testing.T) {
	existing := &TenantSandboxConfig{
		E2B:        &E2BSandboxConfig{APIKey: "old-e2b"},
		SkillImage: &SkillImageConfig{SnapshotID: "snap-1", OwnerFingerprint: "fp-1", Generation: 3},
	}
	incoming := &TenantSandboxConfig{
		E2B:        &E2BSandboxConfig{APIKey: RedactedSecretPlaceholder},
		SkillImage: &SkillImageConfig{SnapshotID: "forged-snap", OwnerFingerprint: "forged-fp"},
	}

	out := mustMergeSandbox(t, incoming, existing)

	require.Equal(t, "snap-1", out.SkillImage.SnapshotID,
		"a settings save must not replace the install-owned snapshot pointer")
	require.Equal(t, "fp-1", out.SkillImage.OwnerFingerprint)
	require.Equal(t, 3, out.SkillImage.Generation)
	out.SkillImage.SnapshotID = "mutated"
	require.Equal(t, "snap-1", existing.SkillImage.SnapshotID,
		"merge must copy SkillImage so later mutation cannot touch the stored row")
}

func TestMergeSandboxConfigForUpdateIgnoresIncomingSkillImageOnCreate(t *testing.T) {
	incoming := &TenantSandboxConfig{
		E2B:        &E2BSandboxConfig{APIKey: "new-e2b"},
		SkillImage: &SkillImageConfig{SnapshotID: "forged-snap"},
	}

	out := mustMergeSandbox(t, incoming, nil)

	require.Nil(t, out.SkillImage, "create must not accept a client-supplied skill image")
}

// The editor never sends skill_image: that pointer is written only by an
// install or a removal. A merge that copied the incoming payload as-is would
// therefore wipe a live snapshot on every "Save runtime config", leaving the skill
// rows in place while every session fell back to the base template. VolumeMount
// is covered here too because the editor omits it for the same reason.
func TestMergeSandboxConfigForUpdateKeepsSkillImageWhenEditorOmitsIt(t *testing.T) {
	existing := &TenantSandboxConfig{
		SandboxType: "cube",
		SkillImage: &SkillImageConfig{
			SnapshotID:       "snap-2",
			Generation:       2,
			BaseTemplateID:   "base-template",
			OwnerFingerprint: "fp-1",
		},
		VolumeMount: &VolumeMountConfig{Enabled: true, VolumeID: "vol-1"},
	}
	incoming := &TenantSandboxConfig{
		SandboxType: "cube",
		Cube:        &CubeSandboxConfig{APIURL: "https://cube.example.com"},
	}

	out := mustMergeSandbox(t, incoming, existing)

	require.NotNil(t, out.SkillImage)
	require.Equal(t, "snap-2", out.SkillImage.SnapshotID)
	require.Equal(t, 2, out.SkillImage.Generation)
	require.Equal(t, "base-template", out.SkillImage.BaseTemplateID)
	require.Equal(t, "fp-1", out.SkillImage.OwnerFingerprint)
	require.NotNil(t, out.VolumeMount)
	require.Equal(t, "vol-1", out.VolumeMount.VolumeID)

	out.SkillImage.SnapshotID = "mutated"
	require.Equal(t, "snap-2", existing.SkillImage.SnapshotID,
		"merge must copy the stored image, not share the pointer")
}

func TestMergeSandboxConfigForUpdateKeepsSkillRolloutWhenEditorOmitsIt(t *testing.T) {
	existing := &TenantSandboxConfig{
		SandboxType:  "cube",
		SkillRollout: SkillRolloutNewSession,
	}
	incoming := &TenantSandboxConfig{
		SandboxType: "cube",
		Cube:        &CubeSandboxConfig{APIURL: "https://cube.example.com"},
	}

	out := mustMergeSandbox(t, incoming, existing)

	require.Equal(t, SkillRolloutNewSession, out.SkillRollout,
		"a runtime save must not reset the skills-panel rollout choice")
}

func TestMergeSandboxConfigForUpdateHonoursExplicitSkillRollout(t *testing.T) {
	existing := &TenantSandboxConfig{SkillRollout: SkillRolloutNewSession}
	incoming := &TenantSandboxConfig{SkillRollout: SkillRolloutNextTurn}

	out := mustMergeSandbox(t, incoming, existing)

	require.Equal(t, SkillRolloutNextTurn, out.SkillRollout)
}

func TestMergeSandboxConfigForUpdateDoesNotMutateInputs(t *testing.T) {
	existing := &TenantSandboxConfig{
		E2B:     &E2BSandboxConfig{APIKey: "old-e2b"},
		EnvVars: map[string]string{"HF_TOKEN": "old-hf"},
	}
	incoming := &TenantSandboxConfig{
		E2B:     &E2BSandboxConfig{APIKey: RedactedSecretPlaceholder},
		EnvVars: map[string]string{"HF_TOKEN": RedactedSecretPlaceholder},
	}

	_ = mustMergeSandbox(t, incoming, existing)

	require.Equal(t, RedactedSecretPlaceholder, incoming.E2B.APIKey,
		"merge must not mutate the incoming payload")
	require.Equal(t, "old-e2b", existing.E2B.APIKey,
		"merge must not mutate the stored config")
}

func mustMergeSandbox(t *testing.T, incoming, existing *TenantSandboxConfig) *TenantSandboxConfig {
	t.Helper()
	out, err := MergeSandboxConfigForUpdate(incoming, existing)
	require.NoError(t, err)
	return out
}

func TestMergeSandboxConfigForUpdateKeepsSecretsWithTheirDestination(t *testing.T) {
	stored := func() *TenantSandboxConfig {
		return &TenantSandboxConfig{
			SandboxType: "cube",
			Cube:        &CubeSandboxConfig{APIURL: "https://old.example", APIKey: "key"},
			EnvVars:     map[string]string{"TOKEN": "secret"},
			Network: &SandboxNetworkPolicy{CubeRules: []CubeEgressRule{{
				Name: "one", Host: "old.example", Path: "/v1",
				Inject: []CubeHeaderInject{{Header: "X-Key", Secret: "header-secret"}},
			}}},
		}
	}
	unchanged := mustMergeSandbox(t, SandboxConfigForResponse(stored(), true), stored())
	require.Equal(t, stored(), unchanged)

	for name, edit := range map[string]func(*TenantSandboxConfig){
		"address": func(c *TenantSandboxConfig) {
			c.Cube.APIURL, c.EnvVars, c.Network = "https://new.example", nil, nil
		},
		"proxy": func(c *TenantSandboxConfig) { c.Cube.ProxyURL = "https://new.example" },
		"backend with stored variables": func(c *TenantSandboxConfig) {
			c.SandboxType, c.Cube, c.Network = "e2b", nil, nil
		},
		"rule host": func(c *TenantSandboxConfig) { c.Network.CubeRules[0].Host = "new.example" },
		"rule path": func(c *TenantSandboxConfig) { c.Network.CubeRules[0].Path = "/" },
	} {
		t.Run(name, func(t *testing.T) {
			next := SandboxConfigForResponse(stored(), true)
			edit(next)
			_, err := MergeSandboxConfigForUpdate(next, stored())
			require.Error(t, err)
		})
	}

	samePlace := SandboxConfigForResponse(stored(), true)
	samePlace.Cube.APIURL = "https://old.example/"
	require.Equal(t, "key", mustMergeSandbox(t, samePlace, stored()).Cube.APIKey)
	keyless := &TenantSandboxConfig{SandboxType: "cube", Cube: &CubeSandboxConfig{APIURL: "https://new.example"}}
	require.Empty(t, mustMergeSandbox(t, keyless, stored()).Cube.APIKey, "the new server needs no key")

	// The editor sends the active provider only.
	withIdle := stored()
	withIdle.E2B = &E2BSandboxConfig{APIURL: "https://idle.example", APIKey: "idle"}
	kept := mustMergeSandbox(t, SandboxConfigForResponse(stored(), true), withIdle)
	require.Equal(t, "secret", kept.EnvVars["TOKEN"])
	require.Nil(t, kept.E2B)

	next := &TenantSandboxConfig{
		SandboxType: "cube", Cube: &CubeSandboxConfig{APIURL: "https://new.example", APIKey: "new"},
	}
	require.Equal(t, "new", mustMergeSandbox(t, next, stored()).Cube.APIKey)
}

// Every field that decides where a secret goes binds it, for each backend.
func TestMergeSandboxConfigForUpdateBindsSecretsToEveryAddressField(t *testing.T) {
	cube := func() *TenantSandboxConfig {
		return &TenantSandboxConfig{
			SandboxType: "cube",
			Cube:        &CubeSandboxConfig{APIURL: "https://old.example", SandboxDomain: "old.example", APIKey: "key"},
			Network: &SandboxNetworkPolicy{CubeRules: []CubeEgressRule{{
				Name: "one", Scheme: "https", SNI: "old.example", Host: "old.example", Methods: []string{"GET"},
				Inject: []CubeHeaderInject{{Header: "X-Key", Secret: "header-secret"}},
			}}},
		}
	}
	e2b := func() *TenantSandboxConfig {
		return &TenantSandboxConfig{
			SandboxType: "e2b",
			E2B:         &E2BSandboxConfig{APIURL: "https://old.example", SandboxDomain: "old.example", APIKey: "key"},
		}
	}
	e2bRule := func() *TenantSandboxConfig {
		return &TenantSandboxConfig{
			SandboxType: "e2b",
			E2B:         &E2BSandboxConfig{APIURL: "https://old.example"},
			Network: &SandboxNetworkPolicy{E2BHostRules: []E2BHostRule{{
				Host: "old.example", Headers: map[string]string{"X-Key": "header-secret"},
			}}},
		}
	}
	docker := func() *TenantSandboxConfig {
		return &TenantSandboxConfig{
			SandboxType: "docker",
			Docker:      &DockerSandboxConfig{Host: "tcp://old.example:2376", TLSCertPath: "/old"},
			EnvVars:     map[string]string{"TOKEN": "secret"},
		}
	}
	for _, tc := range []struct {
		name   string
		stored func() *TenantSandboxConfig
		edit   func(*TenantSandboxConfig)
	}{
		{"cube domain", cube, func(c *TenantSandboxConfig) { c.Cube.SandboxDomain = "new.example" }},
		{"cube private endpoints", cube, func(c *TenantSandboxConfig) { c.AllowPrivateEndpoints = true }},
		{"rule scheme", cube, func(c *TenantSandboxConfig) { c.Network.CubeRules[0].Scheme = "http" }},
		{"rule SNI", cube, func(c *TenantSandboxConfig) { c.Network.CubeRules[0].SNI = "new.example" }},
		{"rule method", cube, func(c *TenantSandboxConfig) { c.Network.CubeRules[0].Methods = []string{"POST"} }},
		{"e2b address", e2b, func(c *TenantSandboxConfig) { c.E2B.APIURL = "https://new.example" }},
		{"e2b address, empty key", e2b, func(c *TenantSandboxConfig) {
			c.E2B.APIURL, c.E2B.APIKey = "https://new.example", ""
		}},
		{"e2b proxy", e2b, func(c *TenantSandboxConfig) { c.E2B.ProxyURL = "https://new.example" }},
		{"e2b domain", e2b, func(c *TenantSandboxConfig) { c.E2B.SandboxDomain = "new.example" }},
		{"e2b address, rule header", e2bRule, func(c *TenantSandboxConfig) { c.E2B.APIURL = "https://new.example" }},
		{"e2b rule host", e2bRule, func(c *TenantSandboxConfig) { c.Network.E2BHostRules[0].Host = "new.example" }},
		{"docker host", docker, func(c *TenantSandboxConfig) { c.Docker.Host = "tcp://new.example:2376" }},
		{"docker certificates", docker, func(c *TenantSandboxConfig) { c.Docker.TLSCertPath = "/new" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next := SandboxConfigForResponse(tc.stored(), true)
			require.Equal(t, tc.stored(), mustMergeSandbox(t, next, tc.stored()), "an unchanged form keeps its secrets")
			next = SandboxConfigForResponse(tc.stored(), true)
			tc.edit(next)
			_, err := MergeSandboxConfigForUpdate(next, tc.stored())
			require.Error(t, err)
		})
	}
}

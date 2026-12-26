package types

import (
	"slices"
	"strconv"
	"strings"

	"github.com/jrmatherly/ai-kb/internal/errors"
	"github.com/jrmatherly/ai-kb/internal/storageallowlist"
	"github.com/jrmatherly/ai-kb/internal/utils"
)

// WebSearchConfigForResponse returns a copy safe for HTTP responses.
// When maskSecrets is true, api_key is omitted and a configured proxy_url
// is replaced with RedactedSecretPlaceholder.
func WebSearchConfigForResponse(cfg *WebSearchConfig, maskSecrets bool) *WebSearchConfig {
	if cfg == nil {
		return nil
	}
	out := *EffectiveWebSearchConfig(cfg)
	if !maskSecrets {
		return &out
	}
	out.APIKey = ""
	if strings.TrimSpace(out.ProxyURL) != "" {
		out.ProxyURL = RedactedSecretPlaceholder
	}
	return &out
}

// ParserEngineConfigForResponse returns a copy with secret fields redacted
// when maskSecrets is true.
func ParserEngineConfigForResponse(cfg *ParserEngineConfig, maskSecrets bool) *ParserEngineConfig {
	if cfg == nil {
		return nil
	}
	out := *cfg
	if !maskSecrets {
		return &out
	}
	if out.MinerUAPIKey != "" {
		out.MinerUAPIKey = RedactedSecretPlaceholder
	}
	if out.MinerUServerAPIKey != "" {
		out.MinerUServerAPIKey = RedactedSecretPlaceholder
	}
	if out.PaddleOCRVLCloudToken != "" {
		out.PaddleOCRVLCloudToken = RedactedSecretPlaceholder
	}
	return &out
}

// StorageEngineConfigForResponse returns a copy with provider secret fields
// redacted when maskSecrets is true.
func StorageEngineConfigForResponse(cfg *StorageEngineConfig, maskSecrets bool) *StorageEngineConfig {
	if cfg == nil {
		return nil
	}
	out := *cfg
	if !maskSecrets {
		return &out
	}
	if out.MinIO != nil {
		minio := *out.MinIO
		if minio.AccessKeyID != "" {
			minio.AccessKeyID = RedactedSecretPlaceholder
		}
		if minio.SecretAccessKey != "" {
			minio.SecretAccessKey = RedactedSecretPlaceholder
		}
		out.MinIO = &minio
	}
	if out.COS != nil {
		cos := *out.COS
		if cos.SecretID != "" {
			cos.SecretID = RedactedSecretPlaceholder
		}
		if cos.SecretKey != "" {
			cos.SecretKey = RedactedSecretPlaceholder
		}
		out.COS = &cos
	}
	if out.TOS != nil {
		tos := *out.TOS
		if tos.AccessKey != "" {
			tos.AccessKey = RedactedSecretPlaceholder
		}
		if tos.SecretKey != "" {
			tos.SecretKey = RedactedSecretPlaceholder
		}
		out.TOS = &tos
	}
	if out.S3 != nil {
		s3 := *out.S3
		if s3.AccessKey != "" {
			s3.AccessKey = RedactedSecretPlaceholder
		}
		if s3.SecretKey != "" {
			s3.SecretKey = RedactedSecretPlaceholder
		}
		out.S3 = &s3
	}
	if out.OSS != nil {
		oss := *out.OSS
		if oss.AccessKey != "" {
			oss.AccessKey = RedactedSecretPlaceholder
		}
		if oss.SecretKey != "" {
			oss.SecretKey = RedactedSecretPlaceholder
		}
		out.OSS = &oss
	}
	if out.KS3 != nil {
		ks3 := *out.KS3
		if ks3.AccessKey != "" {
			ks3.AccessKey = RedactedSecretPlaceholder
		}
		if ks3.SecretKey != "" {
			ks3.SecretKey = RedactedSecretPlaceholder
		}
		out.KS3 = &ks3
	}
	if out.OBS != nil {
		obs := *out.OBS
		if obs.AccessKey != "" {
			obs.AccessKey = RedactedSecretPlaceholder
		}
		if obs.SecretKey != "" {
			obs.SecretKey = RedactedSecretPlaceholder
		}
		out.OBS = &obs
	}
	return &out
}

// CredentialsConfigForResponse returns a copy with app_secret redacted when
// maskSecrets is true.
func CredentialsConfigForResponse(cfg *CredentialsConfig, maskSecrets bool) *CredentialsConfig {
	if cfg == nil {
		return nil
	}
	out := *cfg
	if !maskSecrets {
		return &out
	}
	if out.WeKnoraCloud != nil {
		cloud := *out.WeKnoraCloud
		if cloud.AppSecret != "" {
			cloud.AppSecret = RedactedSecretPlaceholder
		}
		out.WeKnoraCloud = &cloud
	}
	return &out
}

// MergeWebSearchConfigForUpdate applies preserve semantics to secret fields on
// tenant KV PUT.
func MergeWebSearchConfigForUpdate(incoming, existing *WebSearchConfig) *WebSearchConfig {
	out := *EffectiveWebSearchConfig(incoming)
	var prev WebSearchConfig
	if existing != nil {
		prev = *EffectiveWebSearchConfig(existing)
	}
	out.APIKey = PreserveIfRedacted(out.APIKey, prev.APIKey)
	out.ProxyURL = PreserveIfRedacted(out.ProxyURL, prev.ProxyURL)
	return &out
}

// MergeParserEngineConfigForUpdate applies preserve semantics to secret fields
// on tenant KV PUT and on the availability check. The self-hosted MinerU key
// stays with its server: for another one an empty key means "no key", and the
// placeholder is refused. The two cloud keys go to fixed hosts.
func MergeParserEngineConfigForUpdate(incoming, existing *ParserEngineConfig) (*ParserEngineConfig, error) {
	if incoming == nil {
		return nil, nil
	}
	out := *incoming
	var prev ParserEngineConfig
	if existing != nil {
		prev = *existing
	}
	out.MinerUAPIKey = PreserveIfRedacted(out.MinerUAPIKey, prev.MinerUAPIKey)
	from, to := strings.TrimSpace(prev.MinerUEndpoint), strings.TrimSpace(out.MinerUEndpoint)
	switch {
	case from == to || utils.SameHTTPOrigin(from, to):
		out.MinerUServerAPIKey = PreserveIfRedacted(out.MinerUServerAPIKey, prev.MinerUServerAPIKey)
	case out.MinerUServerAPIKey != RedactedSecretPlaceholder:
	case to == "":
		out.MinerUServerAPIKey = ""
	default:
		return nil, errors.NewBadRequestError(
			"The MinerU server address changed. Enter the API key for the new server, or clear it")
	}
	out.PaddleOCRVLCloudToken = PreserveIfRedacted(out.PaddleOCRVLCloudToken, prev.PaddleOCRVLCloudToken)
	// Chat attachment parser rules are configured per agent; preserve any legacy
	// tenant-level rules when the settings UI omits this field on engine updates.
	if incoming.ChatParserEngineRules == nil && existing != nil {
		out.ChatParserEngineRules = existing.ChatParserEngineRules
	}
	return &out, nil
}

// checkStorageSecretsStay refuses to reuse a provider's stored keys for another
// endpoint, region or bucket.
func checkStorageSecretsStay(incoming, existing *StorageEngineConfig) error {
	for _, provider := range storageallowlist.Supported() {
		next := StorageBackendFromLegacy(0, provider, incoming)
		prev := StorageBackendFromLegacy(0, provider, existing)
		if next == nil || prev == nil || next.Config.SameServers(prev.Config, provider) {
			continue
		}
		reused := func(value, stored string) bool {
			// An empty S3 key selects the AWS default credentials.
			return stored != "" && (value == RedactedSecretPlaceholder || value == "" && provider != "s3")
		}
		if reused(next.Config.AccessKeyID, prev.Config.AccessKeyID) ||
			reused(next.Config.SecretAccessKey, prev.Config.SecretAccessKey) {
			return errors.NewBadRequestError(
				"The " + prev.Name + " storage location changed. Enter its access keys again")
		}
	}
	return nil
}

// MergeStorageEngineConfigForUpdate applies preserve semantics to provider
// secret fields on tenant KV PUT.
func MergeStorageEngineConfigForUpdate(incoming, existing *StorageEngineConfig) (*StorageEngineConfig, error) {
	if incoming == nil {
		return nil, nil
	}
	if err := checkStorageSecretsStay(incoming, existing); err != nil {
		return nil, err
	}
	out := *incoming
	if out.MinIO != nil {
		minio := *out.MinIO
		var prev MinIOEngineConfig
		if existing != nil && existing.MinIO != nil {
			prev = *existing.MinIO
		}
		minio.AccessKeyID = PreserveIfRedacted(minio.AccessKeyID, prev.AccessKeyID)
		minio.SecretAccessKey = PreserveIfRedacted(minio.SecretAccessKey, prev.SecretAccessKey)
		out.MinIO = &minio
	}
	if out.COS != nil {
		cos := *out.COS
		var prev COSEngineConfig
		if existing != nil && existing.COS != nil {
			prev = *existing.COS
		}
		cos.SecretID = PreserveIfRedacted(cos.SecretID, prev.SecretID)
		cos.SecretKey = PreserveIfRedacted(cos.SecretKey, prev.SecretKey)
		out.COS = &cos
	}
	if out.TOS != nil {
		tos := *out.TOS
		var prev TOSEngineConfig
		if existing != nil && existing.TOS != nil {
			prev = *existing.TOS
		}
		tos.AccessKey = PreserveIfRedacted(tos.AccessKey, prev.AccessKey)
		tos.SecretKey = PreserveIfRedacted(tos.SecretKey, prev.SecretKey)
		out.TOS = &tos
	}
	if out.S3 != nil {
		s3 := *out.S3
		var prev S3EngineConfig
		if existing != nil && existing.S3 != nil {
			prev = *existing.S3
		}
		// Empty S3 credentials intentionally switch authentication to the AWS
		// default credential chain. Only the response placeholder means "keep
		// the stored value"; treating empty as preserve makes it impossible to
		// migrate an existing static AK/SK configuration to IAM roles.
		if s3.AccessKey == RedactedSecretPlaceholder {
			s3.AccessKey = prev.AccessKey
		}
		if s3.SecretKey == RedactedSecretPlaceholder {
			s3.SecretKey = prev.SecretKey
		}
		out.S3 = &s3
	}
	if out.OSS != nil {
		oss := *out.OSS
		var prev OSSEngineConfig
		if existing != nil && existing.OSS != nil {
			prev = *existing.OSS
		}
		oss.AccessKey = PreserveIfRedacted(oss.AccessKey, prev.AccessKey)
		oss.SecretKey = PreserveIfRedacted(oss.SecretKey, prev.SecretKey)
		out.OSS = &oss
	}
	if out.KS3 != nil {
		ks3 := *out.KS3
		var prev KS3EngineConfig
		if existing != nil && existing.KS3 != nil {
			prev = *existing.KS3
		}
		ks3.AccessKey = PreserveIfRedacted(ks3.AccessKey, prev.AccessKey)
		ks3.SecretKey = PreserveIfRedacted(ks3.SecretKey, prev.SecretKey)
		out.KS3 = &ks3
	}
	if out.OBS != nil {
		obs := *out.OBS
		var prev OBSEngineConfig
		if existing != nil && existing.OBS != nil {
			prev = *existing.OBS
		}
		obs.AccessKey = PreserveIfRedacted(obs.AccessKey, prev.AccessKey)
		obs.SecretKey = PreserveIfRedacted(obs.SecretKey, prev.SecretKey)
		out.OBS = &obs
	}
	return &out, nil
}

// SandboxConfigForResponse returns a copy of cfg safe to serialize into an API
// response. When maskSecrets is true every secret-bearing field is replaced
// with RedactedSecretPlaceholder. Unset secrets stay empty so the UI can tell
// "configured" apart from "not configured".
func SandboxConfigForResponse(cfg *TenantSandboxConfig, maskSecrets bool) *TenantSandboxConfig {
	if cfg == nil {
		return nil
	}
	out := *cfg
	if !maskSecrets {
		return &out
	}
	if out.Cube != nil {
		cube := *out.Cube
		if cube.APIKey != "" {
			cube.APIKey = RedactedSecretPlaceholder
		}
		out.Cube = &cube
	}
	if out.E2B != nil {
		e2b := *out.E2B
		if e2b.APIKey != "" {
			e2b.APIKey = RedactedSecretPlaceholder
		}
		out.E2B = &e2b
	}
	// EnvVars values are encrypted at rest and may hold credentials, so they
	// are masked as a class rather than by name.
	if len(out.EnvVars) > 0 {
		envVars := make(map[string]string, len(out.EnvVars))
		for name, value := range out.EnvVars {
			if value != "" {
				value = RedactedSecretPlaceholder
			}
			envVars[name] = value
		}
		out.EnvVars = envVars
	}
	// Injected headers carry credentials, so they are masked as a class the
	// same way EnvVars values are.
	if out.Network != nil {
		out.Network = out.Network.CloneWithSecrets(func(value string) string {
			if value == "" {
				return ""
			}
			return RedactedSecretPlaceholder
		})
	}
	return &out
}

// sandboxDestination lists the settings that decide where sandbox secrets go.
func sandboxDestination(c *TenantSandboxConfig) []string {
	d := []string{c.SandboxType, strconv.FormatBool(c.AllowPrivateEndpoints)}
	cube, e2b, docker := CubeSandboxConfig{}, E2BSandboxConfig{}, DockerSandboxConfig{}
	if c.Cube != nil {
		cube = *c.Cube
	}
	if c.E2B != nil {
		e2b = *c.E2B
	}
	if c.Docker != nil {
		docker = *c.Docker
	}
	return append(d, cube.APIURL, cube.ProxyURL, cube.SandboxDomain, e2b.APIURL, e2b.ProxyURL, e2b.SandboxDomain,
		docker.Host, docker.TLSCertPath)
}

// sandboxMoved compares inactive providers too: switching to one later must not
// revive a key that moved to another address while it was inactive. A provider
// that incoming leaves out loses its stored key, so its address does not count.
func sandboxMoved(incoming, existing *TenantSandboxConfig) bool {
	prev := *existing
	if incoming.Cube == nil {
		prev.Cube = nil
	}
	if incoming.E2B == nil {
		prev.E2B = nil
	}
	if incoming.Docker == nil {
		prev.Docker = nil
	}
	return !slices.EqualFunc(sandboxDestination(incoming), sandboxDestination(&prev), func(a, b string) bool {
		return a == b || utils.SameHTTPOrigin(a, b)
	})
}

// MergeSandboxConfigForUpdate resolves redacted placeholders in incoming
// against the currently stored config, so a client that never received the
// real secret can submit the rest of the form without wiping it. Pointers
// the editor does not own (SkillImage, VolumeMount) are kept from existing.
// A stored secret is refused once the config points somewhere else.
func MergeSandboxConfigForUpdate(incoming, existing *TenantSandboxConfig) (*TenantSandboxConfig, error) {
	if incoming == nil {
		return nil, nil
	}
	out := *incoming
	moved := existing != nil && sandboxMoved(incoming, existing)
	var mergeErr error
	resolve := func(value, prev string) string {
		if !IsRedactedOrEmpty(value) {
			return value
		}
		if (moved && prev != "") || (value == RedactedSecretPlaceholder && prev == "") {
			mergeErr = errors.NewBadRequestError("A saved sandbox secret stays with the address or rule it was " +
				"entered for. Enter the API key, environment variables and injected headers again")
		}
		return prev
	}

	if out.Cube != nil {
		cube := *out.Cube
		var prev CubeSandboxConfig
		if existing != nil && existing.Cube != nil {
			prev = *existing.Cube
		}
		// The Cube key is optional, so an empty one means that the new server
		// needs none.
		if !moved || cube.APIKey != "" {
			cube.APIKey = resolve(cube.APIKey, prev.APIKey)
		}
		out.Cube = &cube
	}
	if out.E2B != nil {
		e2b := *out.E2B
		var prev E2BSandboxConfig
		if existing != nil && existing.E2B != nil {
			prev = *existing.E2B
		}
		e2b.APIKey = resolve(e2b.APIKey, prev.APIKey)
		out.E2B = &e2b
	}
	// Only keys present in incoming survive: deleting a row in the UI must
	// actually remove the variable rather than silently restore it.
	if len(out.EnvVars) > 0 {
		envVars := make(map[string]string, len(out.EnvVars))
		for name, value := range out.EnvVars {
			prev := ""
			if existing != nil {
				prev = existing.EnvVars[name]
			}
			envVars[name] = resolve(value, prev)
		}
		out.EnvVars = envVars
	}

	// Network is an editor-owned field, so incoming decides its shape; only
	// the credential values fall back to what is stored. Unlike SkillImage,
	// omitting it clears it - the admin deleting every rule must stick.
	if out.Network != nil {
		var prev *SandboxNetworkPolicy
		if existing != nil {
			prev = existing.Network
		}
		out.Network = mergeNetworkPolicyForUpdate(out.Network, prev, resolve)
	}
	if mergeErr != nil {
		return nil, mergeErr
	}

	// SkillImage and VolumeMount are owned by the install / volume paths, not
	// by the sandbox settings form. The editor rebuilds the payload without
	// either field, so copying incoming as-is would wipe a live snapshot on
	// every runtime save and leave sessions booting the base template while the
	// skill rows still claim ready. Reading them from the stored row instead -
	// and clearing when there is no stored row - also means a crafted PUT can
	// neither plant nor wipe a pointer.
	out.SkillImage = nil
	out.VolumeMount = nil
	if existing != nil {
		if existing.SkillImage != nil {
			image := *existing.SkillImage
			out.SkillImage = &image
		}
		if existing.VolumeMount != nil {
			mount := *existing.VolumeMount
			out.VolumeMount = &mount
		}
		// The runtime form omits skill_rollout. An empty incoming value must
		// not reset a saved "new_session" choice; the skills panel sends the
		// explicit next_turn token when the admin switches back.
		if strings.TrimSpace(out.SkillRollout) == "" {
			out.SkillRollout = existing.SkillRollout
		}
	}

	return &out, nil
}

// mergeNetworkPolicyForUpdate resolves redacted injected-header secrets in
// incoming against existing. A Cube secret is found by rule name and header
// name, and only while the rule still matches the same requests: a rule can
// keep its name and point at another host. An E2B header is found by host and
// header name.
func mergeNetworkPolicyForUpdate(
	incoming, existing *SandboxNetworkPolicy, resolve func(value, prev string) string,
) *SandboxNetworkPolicy {
	out := incoming.CloneWithSecrets(func(value string) string { return value })
	// Inbound is always credential-required. Accept the wire field so old
	// clients still decode, then drop it so it cannot persist or reopen.
	out.AllowPublicInbound = false
	if existing == nil {
		existing = &SandboxNetworkPolicy{}
	}

	for i, rule := range out.CubeRules {
		for j, inject := range rule.Inject {
			prev := storedCubeSecret(existing.CubeRules, rule, inject)
			out.CubeRules[i].Inject[j].Secret = resolve(inject.Secret, prev)
		}
	}

	storedE2B := make(map[string]string)
	for _, rule := range existing.E2BHostRules {
		for name, value := range rule.Headers {
			storedE2B[networkSecretKey(rule.Host, name)] = value
		}
	}
	for i, rule := range out.E2BHostRules {
		for name, value := range rule.Headers {
			prev := storedE2B[networkSecretKey(rule.Host, name)]
			out.E2BHostRules[i].Headers[name] = resolve(value, prev)
		}
	}
	return out
}

func storedCubeSecret(stored []CubeEgressRule, rule CubeEgressRule, inject CubeHeaderInject) string {
	for _, old := range stored {
		if old.Scheme != rule.Scheme || old.SNI != rule.SNI || old.Host != rule.Host || old.Path != rule.Path ||
			!slices.EqualFunc(old.Methods, rule.Methods, strings.EqualFold) {
			continue
		}
		for _, header := range old.Inject {
			if networkSecretKey(old.Name, header.Header) == networkSecretKey(rule.Name, inject.Header) {
				return header.Secret
			}
		}
	}
	return ""
}

// networkSecretKey is the identity the merge uses for one injected header.
// Parent (rule name / host) and child (header name) are trimmed and folded so
// a whitespace or HTTP-header case change is not treated as a rename that
// drops the stored secret.
func networkSecretKey(parent, child string) string {
	return strings.ToLower(strings.TrimSpace(parent)) + "\x00" + strings.ToLower(strings.TrimSpace(child))
}

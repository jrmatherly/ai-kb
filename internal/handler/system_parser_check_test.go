package handler

import (
	"testing"

	"github.com/jrmatherly/ai-kb/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParserEngineCheckOverrides_PreservesStoredSecrets(t *testing.T) {
	body := types.ParserEngineConfig{
		MinerUAPIKey:          types.RedactedSecretPlaceholder,
		PaddleOCRVLCloudToken: types.RedactedSecretPlaceholder,
		MinerUEndpoint:        "http://mineru-new",
	}
	existing := &types.ParserEngineConfig{
		MinerUAPIKey:          "mineru-secret",
		PaddleOCRVLCloudToken: "paddle-secret",
		MinerUEndpoint:        "http://mineru-old",
	}

	merged, err := types.MergeParserEngineConfigForUpdate(&body, existing)
	require.NoError(t, err)
	overrides := merged.ToOverridesMap()
	assert.Equal(t, "mineru-secret", overrides["mineru_api_key"])
	assert.Equal(t, "paddle-secret", overrides["paddleocr_vl_cloud_token"])
	assert.Equal(t, "http://mineru-new", overrides["mineru_endpoint"])
}

package types

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWebSearchConfigForResponse_MasksSecrets(t *testing.T) {
	cfg := &WebSearchConfig{
		APIKey:   "search-secret",
		ProxyURL: "http://proxy.internal:8080",
	}
	resp := WebSearchConfigForResponse(cfg, true)
	require.NotNil(t, resp)
	assert.Empty(t, resp.APIKey)
	assert.Equal(t, RedactedSecretPlaceholder, resp.ProxyURL)
}

func TestWebSearchConfigForResponse_Unmasked(t *testing.T) {
	cfg := &WebSearchConfig{APIKey: "search-secret", ProxyURL: "http://proxy"}
	resp := WebSearchConfigForResponse(cfg, false)
	require.NotNil(t, resp)
	assert.Equal(t, "search-secret", resp.APIKey)
	assert.Equal(t, "http://proxy", resp.ProxyURL)
}

func TestMergeWebSearchConfigForUpdate_PreservesRedactedSecrets(t *testing.T) {
	existing := &WebSearchConfig{APIKey: "stored-key", ProxyURL: "http://stored"}
	incoming := &WebSearchConfig{
		APIKey:     "",
		ProxyURL:   RedactedSecretPlaceholder,
		MaxResults: 10,
	}
	merged := MergeWebSearchConfigForUpdate(incoming, existing)
	require.NotNil(t, merged)
	assert.Equal(t, "stored-key", merged.APIKey)
	assert.Equal(t, "http://stored", merged.ProxyURL)
	assert.Equal(t, 10, merged.MaxResults)
}

func TestMergeParserEngineConfigForUpdate_PreservesRedactedSecrets(t *testing.T) {
	existing := &ParserEngineConfig{
		MinerUAPIKey:          "mineru-secret",
		MinerUServerAPIKey:    "mineru-server-secret",
		PaddleOCRVLCloudToken: "paddle-secret",
		MinerUEndpoint:        "http://mineru",
	}
	incoming := &ParserEngineConfig{
		MinerUAPIKey:          RedactedSecretPlaceholder,
		MinerUServerAPIKey:    RedactedSecretPlaceholder,
		PaddleOCRVLCloudToken: RedactedSecretPlaceholder,
		MinerUEndpoint:        "http://mineru/v2",
	}
	merged, err := MergeParserEngineConfigForUpdate(incoming, existing)
	require.NoError(t, err)
	require.NotNil(t, merged)
	assert.Equal(t, "mineru-secret", merged.MinerUAPIKey)
	assert.Equal(t, "mineru-server-secret", merged.MinerUServerAPIKey)
	assert.Equal(t, "paddle-secret", merged.PaddleOCRVLCloudToken)
	assert.Equal(t, "http://mineru/v2", merged.MinerUEndpoint)
}

func TestParserEngineConfigForResponse_MasksMinerUSecrets(t *testing.T) {
	cfg := &ParserEngineConfig{
		MinerUAPIKey:       "mineru-secret",
		MinerUServerAPIKey: "mineru-server-secret",
		MinerUEndpoint:     "http://mineru",
	}
	resp := ParserEngineConfigForResponse(cfg, true)
	require.NotNil(t, resp)
	assert.Equal(t, RedactedSecretPlaceholder, resp.MinerUAPIKey)
	assert.Equal(t, RedactedSecretPlaceholder, resp.MinerUServerAPIKey)
	assert.Equal(t, "http://mineru", resp.MinerUEndpoint)
}

func TestMergeParserEngineConfigForUpdate_PreservesLegacyChatParserRules(t *testing.T) {
	existing := &ParserEngineConfig{
		ChatParserEngineRules: []ParserEngineRule{
			{FileTypes: []string{"pdf"}, Engine: "mineru"},
		},
	}
	incoming := &ParserEngineConfig{
		MinerUEndpoint: "http://mineru-new",
	}
	merged, err := MergeParserEngineConfigForUpdate(incoming, existing)
	require.NoError(t, err)
	require.NotNil(t, merged)
	require.Len(t, merged.ChatParserEngineRules, 1)
	assert.Equal(t, "mineru", merged.ChatParserEngineRules[0].Engine)
}

func TestMergeStorageEngineConfigForUpdate_PreservesRedactedSecrets(t *testing.T) {
	existing := &StorageEngineConfig{
		DefaultProvider: "minio",
		MinIO: &MinIOEngineConfig{
			AccessKeyID:     "access-id",
			SecretAccessKey: "secret-key",
			BucketName:      "bucket",
		},
	}
	incoming := &StorageEngineConfig{
		DefaultProvider: "minio",
		MinIO: &MinIOEngineConfig{
			AccessKeyID:     RedactedSecretPlaceholder,
			SecretAccessKey: RedactedSecretPlaceholder,
			BucketName:      "bucket",
			PathPrefix:      "new-prefix",
		},
	}
	merged, err := MergeStorageEngineConfigForUpdate(incoming, existing)
	require.NoError(t, err)
	require.NotNil(t, merged)
	require.NotNil(t, merged.MinIO)
	assert.Equal(t, "access-id", merged.MinIO.AccessKeyID)
	assert.Equal(t, "secret-key", merged.MinIO.SecretAccessKey)
	assert.Equal(t, "new-prefix", merged.MinIO.PathPrefix)
}

func TestMergeStorageEngineConfigForUpdate_ClearsS3Credentials(t *testing.T) {
	existing := &StorageEngineConfig{
		DefaultProvider: "s3",
		S3: &S3EngineConfig{
			AccessKey:  "stored-access-key",
			SecretKey:  "stored-secret-key",
			Region:     "us-east-1",
			BucketName: "bucket",
		},
	}

	t.Run("empty credentials enable the default credential chain", func(t *testing.T) {
		incoming := &StorageEngineConfig{
			DefaultProvider: "s3",
			S3: &S3EngineConfig{
				AccessKey:  "",
				SecretKey:  "",
				Region:     "us-east-1",
				BucketName: "bucket",
			},
		}
		merged, err := MergeStorageEngineConfigForUpdate(incoming, existing)
		require.NoError(t, err)
		require.NotNil(t, merged)
		require.NotNil(t, merged.S3)
		assert.Empty(t, merged.S3.AccessKey)
		assert.Empty(t, merged.S3.SecretKey)
	})

	t.Run("redacted placeholders preserve stored credentials", func(t *testing.T) {
		incoming := &StorageEngineConfig{
			DefaultProvider: "s3",
			S3: &S3EngineConfig{
				AccessKey:  RedactedSecretPlaceholder,
				SecretKey:  RedactedSecretPlaceholder,
				Region:     "us-east-1",
				BucketName: "bucket",
			},
		}
		merged, err := MergeStorageEngineConfigForUpdate(incoming, existing)
		require.NoError(t, err)
		require.NotNil(t, merged)
		require.NotNil(t, merged.S3)
		assert.Equal(t, "stored-access-key", merged.S3.AccessKey)
		assert.Equal(t, "stored-secret-key", merged.S3.SecretKey)
	})
}

func TestParserEngineConfigForResponse_NilSafe(t *testing.T) {
	assert.Nil(t, ParserEngineConfigForResponse(nil, true))
}

func TestStorageEngineConfigForResponse_NilSafe(t *testing.T) {
	assert.Nil(t, StorageEngineConfigForResponse(nil, true))
}

func TestMergeParserEngineConfigForUpdate_KeepsServerKeyWithItsServer(t *testing.T) {
	existing := &ParserEngineConfig{
		MinerUEndpoint: "http://mineru:8000", MinerUServerAPIKey: "server-secret", MinerUAPIKey: "cloud-secret",
	}
	for _, tc := range []struct {
		name, endpoint, key, want string
		refused                   bool
	}{
		{"other path keeps the key", "http://mineru:8000/v2", RedactedSecretPlaceholder, "server-secret", false},
		{"other host with the placeholder", "http://other:8000", RedactedSecretPlaceholder, "", true},
		{"other port with the placeholder", "http://mineru:9000", RedactedSecretPlaceholder, "", true},
		{"other host without a key", "http://other:8000", "", "", false},
		{"other host with its own key", "http://other:8000", "new", "new", false},
		{"no server any more", "", RedactedSecretPlaceholder, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			merged, err := MergeParserEngineConfigForUpdate(&ParserEngineConfig{
				MinerUEndpoint: tc.endpoint, MinerUServerAPIKey: tc.key, MinerUAPIKey: RedactedSecretPlaceholder,
			}, existing)
			if tc.refused {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, merged.MinerUServerAPIKey)
			assert.Equal(t, "cloud-secret", merged.MinerUAPIKey)
		})
	}
}

func TestMergeStorageEngineConfigForUpdate_KeepsKeysWithTheirLocation(t *testing.T) {
	existing := &StorageEngineConfig{
		MinIO: &MinIOEngineConfig{Endpoint: "old:9000", AccessKeyID: "id", SecretAccessKey: "secret"},
		S3:    &S3EngineConfig{Endpoint: "https://old", AccessKey: "id", SecretKey: "secret"},
	}
	for _, key := range []string{"", RedactedSecretPlaceholder} {
		_, err := MergeStorageEngineConfigForUpdate(&StorageEngineConfig{
			MinIO: &MinIOEngineConfig{Endpoint: "new:9000", AccessKeyID: key, SecretAccessKey: key},
		}, existing)
		require.Error(t, err)
	}
	_, err := MergeStorageEngineConfigForUpdate(
		&StorageEngineConfig{COS: &COSEngineConfig{
			TempBucketName: "t", TempRegion: "evil.example/?", SecretKey: RedactedSecretPlaceholder,
		}},
		&StorageEngineConfig{COS: &COSEngineConfig{TempBucketName: "t", TempRegion: "ap-beijing", SecretKey: "s"}})
	require.Error(t, err)
	_, err = MergeStorageEngineConfigForUpdate(&StorageEngineConfig{
		S3: &S3EngineConfig{Endpoint: "https://new", AccessKey: "id", SecretKey: RedactedSecretPlaceholder},
	}, existing)
	require.Error(t, err)

	merged, err := MergeStorageEngineConfigForUpdate(&StorageEngineConfig{
		MinIO: &MinIOEngineConfig{Endpoint: "new:9000", AccessKeyID: "new", SecretAccessKey: "new"},
		S3:    &S3EngineConfig{Endpoint: "https://new"},
	}, existing)
	require.NoError(t, err)
	assert.Equal(t, "new", merged.MinIO.SecretAccessKey)
	assert.Empty(t, merged.S3.SecretKey, "an empty S3 key selects the AWS default credentials")
}

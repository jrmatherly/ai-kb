package utils

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMentionsStatusIgnoresLongerNumbers(t *testing.T) {
	require.True(t, MentionsStatus("API request failed with status 401: no", "401"))
	require.True(t, MentionsStatus("StatusCode: 404, RequestID: x", "404"))
	require.False(t, MentionsStatus(`Post "http://127.0.0.1:40111/v1": EOF`, "401"))
}

// Tencent COS bucket names end in a number, and the error holds the bucket URL.
func TestStorageHintIgnoresTheBucketNumber(t *testing.T) {
	err := errors.New("HEAD https://docs-1254031234.cos.ap-guangzhou.myqcloud.com/: 404 NoSuchBucket")
	require.Contains(t, SanitizeStorageConnectivityError(err), "Bucket does not exist")
}

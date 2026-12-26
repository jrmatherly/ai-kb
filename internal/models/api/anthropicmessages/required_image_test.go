package anthropicmessages

import (
	"testing"

	"github.com/jrmatherly/ai-kb/internal/models/api"
	"github.com/stretchr/testify/require"
)

// An image that cannot be loaded is left out of the body. A call that needs it
// must fail then, and one that does not goes on with the text.
func TestRequiredImageMustBeLoadable(t *testing.T) {
	t.Setenv("LOCAL_STORAGE_BASE_DIR", t.TempDir())
	c := newClient(t, "https://example.com", nil)
	required := &api.Options{MaxTokens: 10, RequireImageInput: true}
	missing := []api.Message{{Role: "user", Content: "describe", Images: []string{"local://missing.png"}}}

	_, err := c.BuildRequestBody(missing, required, false)
	require.ErrorIs(t, err, api.ErrImagesNotSent)
	_, err = c.BuildRequestBody(missing, &api.Options{MaxTokens: 10}, false)
	require.NoError(t, err)

	loadable := []api.Message{{Role: "user", Content: "describe", Images: []string{"data:image/png;base64,AAAA"}}}
	_, err = c.BuildRequestBody(loadable, required, false)
	require.NoError(t, err)
}

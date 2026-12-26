package vlm

import (
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jrmatherly/ai-kb/internal/models/api"
	"github.com/jrmatherly/ai-kb/internal/models/utils/ollama"
	"github.com/jrmatherly/ai-kb/internal/types"
	"github.com/stretchr/testify/require"
)

// textOnlyCompletions holds a valid "a cat" answer per wire protocol.
var textOnlyCompletions = map[string]string{
	"openai-completions": `{"choices":[{"index":0,"finish_reason":"stop",` +
		`"message":{"role":"assistant","content":"a cat"}}]}`,
	"openai-responses": `{"id":"r","status":"completed","output":[{"type":"message","role":"assistant",` +
		`"content":[{"type":"output_text","text":"a cat"}]}]}`,
	"anthropic-messages": `{"id":"m","type":"message","role":"assistant","stop_reason":"end_turn",` +
		`"content":[{"type":"text","text":"a cat"}]}`,
	"google-generative-ai": `{"candidates":[{"finishReason":"STOP",` +
		`"content":{"role":"model","parts":[{"text":"a cat"}]}}]}`,
}

// newTextOnlyVLM talks to a model that refuses images and answers text, so an
// answer proves that the image was dropped on the way.
func newTextOnlyVLM(t *testing.T, protocol string, compat map[string]any) (*RemoteAPIVLM, *atomic.Int32) {
	t.Helper()
	withVLMSSRFWhitelist(t, "127.0.0.1")
	calls := &atomic.Int32{}
	image := base64.StdEncoding.EncodeToString(testPNG)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(string(body), image) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"message":"this model does not support image input"}}`)
			return
		}
		_, _ = io.WriteString(w, textOnlyCompletions[protocol])
	}))
	t.Cleanup(server.Close)

	v, err := NewRemoteAPIVLM(&Config{
		BaseURL: server.URL, ModelName: "text-only", APIKey: "sk-test", Provider: "generic",
		Spec: &types.ModelSpecOverride{API: protocol, Compat: compat},
	})
	require.NoError(t, err)
	return v, calls
}

func TestVisionCallFailsWhenTheModelRefusesTheImage(t *testing.T) {
	for protocol := range textOnlyCompletions {
		t.Run(protocol, func(t *testing.T) {
			v, calls := newTextOnlyVLM(t, protocol, nil)
			got, err := v.Predict(t.Context(), [][]byte{testPNG}, "describe")
			require.ErrorContains(t, err, "does not support image input")
			require.Empty(t, got)
			require.EqualValues(t, 1, calls.Load())
		})
	}
}

func TestVisionCallFailsWhenTheSettingsFlattenImages(t *testing.T) {
	v, calls := newTextOnlyVLM(t, "openai-completions", map[string]any{"supports_multi_content": false})
	_, err := v.Predict(t.Context(), [][]byte{testPNG}, "describe")
	require.ErrorIs(t, err, api.ErrImagesNotSent)
	require.Zero(t, calls.Load())
}

func TestVisionCallNeedsImageBytes(t *testing.T) {
	remote, calls := newTextOnlyVLM(t, "openai-completions", nil)
	for name, v := range map[string]VLM{
		"remote": remote,
		"ollama": &OllamaVLM{modelName: "m", ollamaService: &ollama.OllamaService{}},
		"cloud":  &WeKnoraCloudVLM{modelName: "m", client: http.DefaultClient},
	} {
		t.Run(name, func(t *testing.T) {
			for _, images := range [][][]byte{nil, {}, {nil}, {{}}} {
				_, err := v.Predict(t.Context(), images, "describe")
				require.ErrorContains(t, err, "no image")
			}
		})
	}
	require.Zero(t, calls.Load())
}

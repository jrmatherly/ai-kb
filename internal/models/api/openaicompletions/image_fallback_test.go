package openaicompletions

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jrmatherly/ai-kb/internal/models/api"
	"github.com/jrmatherly/ai-kb/internal/types"
	secutils "github.com/jrmatherly/ai-kb/internal/utils"
	"github.com/stretchr/testify/require"
)

// Ordinary chat goes on without the picture when the model cannot read it.
func TestChatStillRetriesWithoutImages(t *testing.T) {
	t.Setenv("SSRF_WHITELIST", "127.0.0.1")
	secutils.ResetSSRFWhitelistForTest()
	t.Cleanup(secutils.ResetSSRFWhitelistForTest)

	messages := []api.Message{{Role: "user", MultiContent: []api.MessageContentPart{
		{Type: "text", Text: "what is this?"},
		{Type: "image_url", ImageURL: &api.ImageURL{URL: "data:image/png;base64,AAAA"}},
	}}}
	for name, opts := range map[string]*api.Options{"nil options": nil, "default options": {}} {
		for _, stream := range []bool{false, true} {
			t.Run(name+map[bool]string{false: "/chat", true: "/stream"}[stream], func(t *testing.T) {
				var calls atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					body, _ := io.ReadAll(r.Body)
					if strings.Contains(string(body), "image_url") {
						w.WriteHeader(http.StatusBadRequest)
						_, _ = io.WriteString(w, `{"error":{"message":"this model does not support image input"}}`)
						return
					}
					if stream {
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = io.WriteString(w, `data: {"choices":[{"index":0,"delta":{"content":"a cat"},`+
							`"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
						return
					}
					_, _ = io.WriteString(w, `{"choices":[{"index":0,"message":{"content":"a cat"},`+
						`"finish_reason":"stop"}]}`)
				}))
				defer server.Close()
				c := newClient(t, func(cfg *Config) { cfg.Endpoint.BaseURL = server.URL })

				refused := 0
				ctx := types.WithImagesRefusedHook(t.Context(), func() { refused++ })
				var answer string
				if stream {
					ch, err := c.ChatStream(ctx, messages, opts)
					require.NoError(t, err)
					for chunk := range ch {
						answer += chunk.Content
					}
				} else {
					resp, err := c.Chat(ctx, messages, opts)
					require.NoError(t, err)
					answer = resp.Content
				}
				require.Equal(t, "a cat", answer)
				require.EqualValues(t, 2, calls.Load())
				require.Equal(t, 1, refused, "the caller learns that the picture was left out")
			})
		}
	}
}

// Vendors that only take plain text get the message without its pictures.
func TestChatReportsPicturesLeftOutBySettings(t *testing.T) {
	t.Setenv("SSRF_WHITELIST", "127.0.0.1")
	secutils.ResetSSRFWhitelistForTest()
	t.Cleanup(secutils.ResetSSRFWhitelistForTest)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"choices":[{"index":0,"message":{"content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	c := newClient(t, func(cfg *Config) {
		cfg.Endpoint.BaseURL = server.URL
		cfg.Settings.SupportsMultiContent = false
	})
	for images, want := range map[string]bool{"": false, "data:image/png;base64,AAAA": true} {
		message := api.Message{Role: "user", Content: "what is this?"}
		if images != "" {
			message.Images = []string{images}
		}
		refused := false
		ctx := types.WithImagesRefusedHook(t.Context(), func() { refused = true })
		_, err := c.Chat(ctx, []api.Message{message}, nil)
		require.NoError(t, err)
		require.Equal(t, want, refused)
	}
}

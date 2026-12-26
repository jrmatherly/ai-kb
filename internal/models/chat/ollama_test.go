package chat

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jrmatherly/ai-kb/internal/models/api"
	"github.com/jrmatherly/ai-kb/internal/models/utils/ollama"
	secutils "github.com/jrmatherly/ai-kb/internal/utils"
)

func TestResolveImageForOllamaRejectsInternalURL(t *testing.T) {
	t.Setenv("SSRF_WHITELIST", "")
	secutils.ResetSSRFWhitelistForTest()
	t.Cleanup(secutils.ResetSSRFWhitelistForTest)

	if data := resolveImageForOllama("http://169.254.169.254/latest/meta-data/"); data != nil {
		t.Fatalf("resolveImageForOllama returned data for blocked internal URL")
	}
}

func TestResolveImageForOllamaBlocksRedirectToInternalURL(t *testing.T) {
	t.Setenv("SSRF_WHITELIST", "127.0.0.1")
	secutils.ResetSSRFWhitelistForTest()
	t.Cleanup(secutils.ResetSSRFWhitelistForTest)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	}))
	defer server.Close()

	if data := resolveImageForOllama(server.URL); data != nil {
		t.Fatalf("resolveImageForOllama returned data after redirect to blocked internal URL")
	}
}

func TestResolveImageForOllamaRejectsAnErrorPage(t *testing.T) {
	t.Setenv("SSRF_WHITELIST", "127.0.0.1")
	secutils.ResetSSRFWhitelistForTest()
	t.Cleanup(secutils.ResetSSRFWhitelistForTest)
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	if data := resolveImageForOllama(server.URL); data != nil {
		t.Fatalf("a 404 page was used as an image: %q", data)
	}
}

// Graph extraction tells a prose refusal from an answer cut off by num_predict
// through FinishReason, so the non-streaming Chat must carry Ollama's
// done_reason instead of leaving it empty.
func TestOllamaChatPropagatesDoneReason(t *testing.T) {
	for _, reason := range []string{"stop", "length"} {
		t.Run(reason, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/":
					w.WriteHeader(http.StatusOK)
				case "/api/tags":
					_, _ = fmt.Fprint(w, `{"models":[{"name":"m:latest"}]}`)
				case "/api/chat":
					_, _ = fmt.Fprintf(w, `{"model":"m","message":{"role":"assistant","content":"Step 1"},`+
						`"done":true,"done_reason":%q,"eval_count":3}`, reason)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			t.Setenv("OLLAMA_BASE_URL", server.URL)
			t.Setenv("OLLAMA_OPTIONAL", "")
			svc, err := ollama.GetOllamaService()
			if err != nil {
				t.Fatal(err)
			}

			c := &OllamaChat{modelName: "m", ollamaService: svc}
			resp, err := c.Chat(context.Background(), []Message{{Role: "user", Content: "hi"}}, &ChatOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if resp.FinishReason != reason {
				t.Fatalf("FinishReason = %q, want %q", resp.FinishReason, reason)
			}
		})
	}
}

// An image that cannot be loaded is left out of the request. A call that needs
// it must fail then, and one that does not goes on with the text.
func TestOllamaChatRequiresALoadableImage(t *testing.T) {
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			_, _ = fmt.Fprint(w, `{"models":[{"name":"m:latest"}]}`)
		case "/api/chat":
			calls++
			_, _ = fmt.Fprint(w, `{"model":"m","message":{"role":"assistant","content":"a cat"},"done":true}`)
		}
	}))
	defer server.Close()
	t.Setenv("OLLAMA_BASE_URL", server.URL)
	t.Setenv("OLLAMA_OPTIONAL", "")
	t.Setenv("LOCAL_STORAGE_BASE_DIR", t.TempDir())
	svc, err := ollama.GetOllamaService()
	if err != nil {
		t.Fatal(err)
	}
	c, err := NewOllamaChat(&ChatConfig{ModelName: "m"}, svc)
	if err != nil {
		t.Fatal(err)
	}
	messages := []Message{{Role: "user", Content: "describe", Images: []string{"local://missing.png"}}}

	required := &ChatOptions{RequireImageInput: true}
	if _, err := c.Chat(t.Context(), messages, required); !errors.Is(err, api.ErrImagesNotSent) {
		t.Errorf("Chat error = %v, want ErrImagesNotSent", err)
	}
	if _, err := c.ChatStream(t.Context(), messages, required); !errors.Is(err, api.ErrImagesNotSent) {
		t.Errorf("ChatStream error = %v, want ErrImagesNotSent", err)
	}
	partial := []Message{{Role: "user", Content: "describe", Images: []string{
		"data:image/png;base64,AAAA", "local://missing.png",
	}}}
	if _, err := c.Chat(t.Context(), partial, required); !errors.Is(err, api.ErrImagesNotSent) {
		t.Errorf("Chat with one of two images: error = %v, want ErrImagesNotSent", err)
	}
	if calls != 0 {
		t.Errorf("calls = %d, want none", calls)
	}
	if resp, err := c.Chat(t.Context(), messages, &ChatOptions{}); err != nil || resp.Content != "a cat" {
		t.Errorf("ordinary chat: resp = %+v, err = %v", resp, err)
	}
}

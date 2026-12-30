package handler

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	modelapi "github.com/jrmatherly/ai-kb/internal/models/api"
	"github.com/jrmatherly/ai-kb/internal/types"
	"github.com/jrmatherly/ai-kb/internal/utils"
	"github.com/stretchr/testify/require"
)

// sentModelRequest is what the fake model server received.
type sentModelRequest struct{ authorization, body string }

type remoteCheckResult struct {
	Available bool   `json:"available"`
	Message   string `json:"message"`
}

func completion(content string) string {
	encoded, _ := json.Marshal(content)
	return `{"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":` +
		string(encoded) + `}}]}`
}

// newFakeModelServer answers every request with status and body. A zero status
// never answers.
func newFakeModelServer(t *testing.T, status int, body string) (string, func() []sentModelRequest) {
	t.Helper()
	var mu sync.Mutex
	var sent []sentModelRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		mu.Lock()
		sent = append(sent, sentModelRequest{r.Header.Get("Authorization"), string(data)})
		mu.Unlock()
		if status == 0 {
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	utils.SetSSRFWhitelistFromRaw("127.0.0.1")
	t.Cleanup(func() { utils.SetSSRFWhitelistFromRaw("") })
	return srv.URL, func() []sentModelRequest {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(sent)
	}
}

func runRemoteCheck(
	ctx context.Context, t *testing.T, h *InitializationHandler, request map[string]any,
) (remoteCheckResult, error) {
	t.Helper()
	body, err := json.Marshal(request)
	require.NoError(t, err)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	ctx = context.WithValue(ctx, types.TenantInfoContextKey, &types.Tenant{ID: 1})
	c.Request = httptest.NewRequest(http.MethodPost, "/initialization/remote/check", bytes.NewReader(body)).
		WithContext(ctx)
	h.CheckRemoteModel(c)
	if len(c.Errors) > 0 {
		return remoteCheckResult{}, c.Errors.Last().Err
	}
	var result struct {
		Data remoteCheckResult `json:"data"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &result))
	return result.Data, nil
}

var dataURIPattern = regexp.MustCompile(`data:image/png;base64,([A-Za-z0-9+/=]+)`)

func TestVisionCheck(t *testing.T) {
	refused := `{"error":{"message":"this model does not support image input"}}`
	for _, tc := range []struct {
		name, body string
		status     int
		available  bool
		message    string
	}{
		{"reads the image", completion(" A red square\n"), 200, true, "Connected. The model says: A red square"},
		{"refuses images", refused, 400, false, "The model does not accept images: "},
		{"unknown model", `{"error":{"message":"model not found"}}`, 400, false, "model not found"},
		{
			"unknown model named vision", `{"error":{"message":"Invalid model name passed in model=qwen-vision"}}`,
			400, false, "Connection failed: ",
		},
		{"wrong key", `{"error":{"message":"invalid api key"}}`, 401, false, "Authentication failed"},
		{"empty answer", completion("  "), 200, false, "The vision model gave no answer"},
		{"no answer in time", "", 0, false, "Connection timed out"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url, sent := newFakeModelServer(t, tc.status, tc.body)
			ctx := t.Context()
			if tc.status == 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 200*time.Millisecond)
				defer cancel()
			}
			result, err := runRemoteCheck(ctx, t, &InitializationHandler{}, map[string]any{
				"modelType": "VLLM", "modelName": "vision", "baseUrl": url, "apiKey": "sk-test",
			})
			require.NoError(t, err)
			require.Equal(t, tc.available, result.Available, result.Message)
			require.Contains(t, result.Message, tc.message)

			require.Len(t, sent(), 1)
			match := dataURIPattern.FindStringSubmatch(sent()[0].body)
			require.NotNil(t, match, "the request holds no PNG")
			data, err := base64.StdEncoding.DecodeString(match[1])
			require.NoError(t, err)
			img, err := png.Decode(bytes.NewReader(data))
			require.NoError(t, err)
			require.Equal(t, color.RGBAModel.Convert(color.White), color.RGBAModel.Convert(img.At(5, 5)))
			require.Equal(t, color.RGBA{R: 220, A: 255}, color.RGBAModel.Convert(img.At(64, 64)))
		})
	}
}

func TestVisionCheckCutsALongAnswer(t *testing.T) {
	url, _ := newFakeModelServer(t, 200, completion(strings.Repeat("\u00e9", 500)))
	result, err := runRemoteCheck(t.Context(), t, &InitializationHandler{}, map[string]any{
		"modelType": "VLLM", "modelName": "vision", "baseUrl": url,
	})
	require.NoError(t, err)
	require.True(t, result.Available)
	require.Equal(t, "Connected. The model says: "+strings.Repeat("\u00e9", 200), result.Message)
}

func TestVisionCheckUsesTheStoredModel(t *testing.T) {
	url, sent := newFakeModelServer(t, 200, completion("A red square"))
	stored := &types.Model{
		ID: "m-1", Type: types.ModelTypeVLLM, Source: types.ModelSourceRemote,
		Parameters: types.ModelParameters{BaseURL: url, APIKey: "sk-stored"},
	}
	h := &InitializationHandler{modelService: &stubFillSecretsModelService{
		getModelByID: func(context.Context, string) (*types.Model, error) { return stored, nil },
	}}

	t.Run("key", func(t *testing.T) {
		result, err := runRemoteCheck(t.Context(), t, h, map[string]any{
			"modelType": "VLLM", "modelName": "vision", "baseUrl": url, "modelId": "m-1",
		})
		require.NoError(t, err)
		require.True(t, result.Available, result.Message)
		require.Equal(t, "Bearer sk-stored", sent()[0].authorization)
	})

	// The request carries every secret, so only the missing interface makes the
	// lookup necessary.
	t.Run("interface", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			rowType   types.ModelType
			requested string
			want      string
		}{
			{"stored", types.ModelTypeVLLM, "", "ollama"},
			{"request wins", types.ModelTypeVLLM, "openai", "openai"},
			{"row of another type", types.ModelTypeKnowledgeQA, "", ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				stored.Type, stored.Parameters.InterfaceType = tc.rowType, "ollama"
				req := &ModelTestRequest{
					ModelID: "m-1", BaseURL: url, APIKey: "k", AppSecret: "s", InterfaceType: tc.requested,
					ExtraConfig: map[string]string{}, Spec: &types.ModelSpecOverride{},
				}
				require.NoError(t, h.fillSecretsFromStoredModel(t.Context(), req, types.ModelTypeVLLM))
				require.Equal(t, tc.want, req.InterfaceType)
			})
		}
	})

	t.Run("interface through the endpoint", func(t *testing.T) {
		stored.Type, stored.Parameters.InterfaceType = types.ModelTypeVLLM, "ollama"
		before := len(sent())
		result, err := runRemoteCheck(t.Context(), t, h, map[string]any{
			"modelType": "VLLM", "modelName": "vision", "baseUrl": url, "modelId": "m-1",
		})
		require.NoError(t, err)
		require.False(t, result.Available)
		require.Contains(t, result.Message, "ollama service is required")
		require.Len(t, sent(), before)
	})

	t.Run("base URL is required", func(t *testing.T) {
		_, err := runRemoteCheck(t.Context(), t, h, map[string]any{
			"modelType": "VLLM", "modelName": "vision", "modelId": "m-1", "apiKey": "k",
		})
		require.ErrorContains(t, err, "Base URL")
	})
}

func TestRemoteCheckModelType(t *testing.T) {
	for _, modelType := range []string{"", "KnowledgeQA"} {
		t.Run("chat/"+modelType, func(t *testing.T) {
			url, sent := newFakeModelServer(t, 400, `{"error":{"message":"max_tokens is too small"}}`)
			request := map[string]any{"modelName": "chat", "baseUrl": url}
			if modelType != "" {
				request["modelType"] = modelType
			}
			result, err := runRemoteCheck(t.Context(), t, &InitializationHandler{}, request)
			require.NoError(t, err)
			require.True(t, result.Available, result.Message)
			require.Len(t, sent(), 1)
			require.NotContains(t, sent()[0].body, "image")
		})
	}
	t.Run("Embedding", func(t *testing.T) {
		url, sent := newFakeModelServer(t, 200, completion("x"))
		_, err := runRemoteCheck(t.Context(), t, &InitializationHandler{}, map[string]any{
			"modelType": "Embedding", "modelName": "chat", "baseUrl": url,
		})
		require.ErrorContains(t, err, "modelType must be KnowledgeQA or VLLM")
		require.Empty(t, sent())
	})
}

// The message carries the server's address, whose port can contain a status code.
func TestClassifyConnectionErrorIgnoresCodesInsideNumbers(t *testing.T) {
	for message, hint := range map[string]string{
		`Post "http://127.0.0.1:40111/chat/completions": context deadline exceeded`: "Connection timed out",
		`Post "http://127.0.0.1:40399/v1": dial tcp: connection refused`:            "Cannot reach the server",
		"API request failed with status 401: no":                                    "Authentication failed",
		"API request failed with status 403: no":                                    "Permission denied",
		"API request failed with status 404: no":                                    "API endpoint not found",
	} {
		require.Contains(t, classifyConnectionError(message), hint, message)
	}
}

func TestModelServerFailed(t *testing.T) {
	for _, tc := range []struct {
		err    error
		failed bool
	}{
		{&modelapi.TransportError{Op: "send request", Err: io.EOF}, true},
		{&modelapi.TransportError{Op: "send request", Err: x509.UnknownAuthorityError{}}, true},
		{&modelapi.HTTPError{StatusCode: http.StatusServiceUnavailable}, true},
		{&modelapi.HTTPError{StatusCode: http.StatusBadRequest}, false},
		{errors.New("transcription reply carries no text"), false},
	} {
		require.Equal(t, tc.failed, modelServerFailed(fmt.Errorf("transcription: %w", tc.err)), "%v", tc.err)
	}
}

// The check sends a silent clip, so an answer that only rejects the clip still
// proves the connection.
func TestASRCheck(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    int
		available bool
		message   string
	}{
		{"clip rejected", http.StatusBadRequest, true, ""},
		{"wrong key", http.StatusUnauthorized, false, "Authentication failed"},
		{"no permission", http.StatusForbidden, false, "Permission denied"},
		{"no answer in time", 0, false, "Connection timed out"},
		{"server error", http.StatusInternalServerError, false, "Connection failed"},
		{"gateway error", http.StatusBadGateway, false, "Connection failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url, _ := newFakeModelServer(t, tc.status, `{"error":{"message":"no"}}`)
			// The errors carry the address, and 40111 holds a status code.
			body, err := json.Marshal(map[string]any{
				"modelName": "whisper", "baseUrl": url + "/p40111", "apiKey": "sk-test",
			})
			require.NoError(t, err)
			ctx := t.Context()
			if tc.status == 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 200*time.Millisecond)
				defer cancel()
			}
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			ctx = context.WithValue(ctx, types.TenantInfoContextKey, &types.Tenant{ID: 1})
			c.Request = httptest.NewRequest(http.MethodPost, "/initialization/asr/check", bytes.NewReader(body)).
				WithContext(ctx)
			(&InitializationHandler{}).CheckASRModel(c)
			require.Empty(t, c.Errors)
			var result struct {
				Data remoteCheckResult `json:"data"`
			}
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &result))
			require.Equal(t, tc.available, result.Data.Available, result.Data.Message)
			require.Contains(t, result.Data.Message, tc.message)
		})
	}
}

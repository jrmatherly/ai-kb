package client

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestModelChecksReadAvailable(t *testing.T) {
	type check func(*Client, context.Context, map[string]string) (*ModelCheckResult, error)
	for path, call := range map[string]check{
		"/api/v1/initialization/remote/check":   (*Client).CheckRemoteModel,
		"/api/v1/initialization/embedding/test": (*Client).TestEmbeddingModel,
		"/api/v1/initialization/rerank/check":   (*Client).CheckRerankModel,
	} {
		for body, want := range map[string]ModelCheckResult{
			`{"success":true,"data":{"available":true,"message":"connected"}}`: {Success: true, Message: "connected"},
			`{"success":true,"data":{"available":false,"message":"bad key"}}`:  {Message: "bad key"},
		} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != path {
					t.Errorf("path = %s, want %s", r.URL.Path, path)
				}
				_, _ = io.WriteString(w, body)
			}))
			got, err := call(NewClient(srv.URL), context.Background(), map[string]string{"modelName": "m"})
			srv.Close()
			if err != nil {
				t.Fatalf("%s: %v", path, err)
			}
			if *got != want {
				t.Errorf("%s: got %+v, want %+v", path, *got, want)
			}
		}
	}
}

func TestInitializeByKBSendsNestedConfig(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/initialization/initialize/kb-1" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		_, _ = io.WriteString(w, `{"success":true}`)
	}))
	defer srv.Close()

	err := NewClient(srv.URL).InitializeByKB(context.Background(), "kb-1", &InitializationConfig{
		LLM:       InitModelConfig{Source: "remote", ModelName: "chat", BaseURL: "https://llm.example.com/v1"},
		Embedding: InitEmbeddingConfig{Source: "remote", ModelName: "embed", Dimension: 1024},
		DocumentSplitting: InitDocumentSplitting{
			ChunkSize: 512, ChunkOverlap: 64, Separators: []string{"\n"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"llm":       map[string]any{"source": "remote", "modelName": "chat", "baseUrl": "https://llm.example.com/v1"},
		"embedding": map[string]any{"source": "remote", "modelName": "embed", "dimension": float64(1024)},
		"documentSplitting": map[string]any{
			"chunkSize": float64(512), "chunkOverlap": float64(64), "separators": []any{"\n"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("body = %v, want %v", got, want)
	}
}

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

func TestMultimodalResultReadsSuccess(t *testing.T) {
	var got ModelCheckResult
	if err := json.Unmarshal([]byte(`{"success":true}`), &got); err != nil || !got.Success {
		t.Errorf("got %+v, %v", got, err)
	}
}

// The server reads a form with an image part whose type is image/*.
func TestMultimodalFunctionSendsForm(t *testing.T) {
	image := []byte("\x89PNG\r\n\x1a\npixels")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/initialization/multimodal/test" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("X-API-Key"); got != "key" {
			t.Errorf("API key = %q", got)
		}
		if got := r.FormValue("vlm_model"); got != "vision" {
			t.Errorf("vlm_model = %q", got)
		}
		file, header, err := r.FormFile("image")
		if err != nil {
			t.Error(err)
			return
		}
		body, _ := io.ReadAll(file)
		if string(body) != string(image) || header.Filename != `a "b".png` {
			t.Errorf("image %q = %q", header.Filename, body)
		}
		if got := header.Header.Get("Content-Type"); got != "image/png" {
			t.Errorf("image type = %q", got)
		}
		_, _ = io.WriteString(w, `{"success":true,"data":{"success":true}}`)
	}))
	defer srv.Close()

	got, err := NewClient(srv.URL, WithAPIKey("key")).TestMultimodalFunction(
		context.Background(), `a "b".png`, image, map[string]string{"vlm_model": "vision"})
	if err != nil || !got.Success {
		t.Errorf("got %+v, %v", got, err)
	}
}

// The server ignores an unknown section and still answers success, so every
// name is checked against its InitializationRequest.
func TestInitializeByKBSendsEverySection(t *testing.T) {
	var got any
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

	required := InitializationConfig{
		LLM:               InitModelConfig{Source: "remote", ModelName: "chat"},
		Embedding:         InitEmbeddingConfig{Source: "remote", ModelName: "embed"},
		DocumentSplitting: InitDocumentSplitting{ChunkSize: 512, Separators: []string{"\n"}},
	}
	full := required
	full.LLM.BaseURL, full.LLM.APIKey = "u", "k"
	full.Embedding.BaseURL, full.Embedding.APIKey, full.Embedding.Dimension = "u", "k", 1024
	full.Rerank = InitRerankConfig{Enabled: true, ModelName: "rr", BaseURL: "u", APIKey: "k"}
	full.Multimodal = InitMultimodalConfig{
		Enabled: true, StorageType: "cos",
		VLM: &InitVLMConfig{ModelName: "v", BaseURL: "u", APIKey: "k", InterfaceType: "openai"},
		COS: &InitCOSStorage{
			SecretID: "i", SecretKey: "s", Region: "r", BucketName: "b", AppID: "a", PathPrefix: "p",
		},
		Minio: &InitMinioStorage{BucketName: "b", PathPrefix: "p"},
	}
	full.NodeExtract = InitNodeExtractConfig{
		Enabled: true, Text: "t", Tags: []string{"knows"},
		Nodes:     []InitGraphNode{{Name: "Ann", Attributes: []string{"x"}}},
		Relations: []InitGraphRelation{{Node1: "Ann", Node2: "Bob", Type: "knows"}},
	}
	for _, tc := range []struct {
		config InitializationConfig
		want   string
	}{
		{config: required, want: `{
			"llm": {"source":"remote","modelName":"chat"},
			"embedding": {"source":"remote","modelName":"embed"},
			"documentSplitting": {"chunkSize":512,"chunkOverlap":0,"separators":["\n"]}
		}`},
		{config: full, want: `{
			"llm": {"source":"remote","modelName":"chat","baseUrl":"u","apiKey":"k"},
			"embedding": {"source":"remote","modelName":"embed","baseUrl":"u","apiKey":"k","dimension":1024},
			"rerank": {"enabled":true,"modelName":"rr","baseUrl":"u","apiKey":"k"},
			"multimodal": {
				"enabled":true, "storageType":"cos",
				"vlm": {"modelName":"v","baseUrl":"u","apiKey":"k","interfaceType":"openai"},
				"cos": {"secretId":"i","secretKey":"s","region":"r","bucketName":"b","appId":"a","pathPrefix":"p"},
				"minio": {"bucketName":"b","pathPrefix":"p"}
			},
			"documentSplitting": {"chunkSize":512,"chunkOverlap":0,"separators":["\n"]},
			"nodeExtract": {
				"enabled":true, "text":"t", "tags":["knows"],
				"nodes": [{"name":"Ann","attributes":["x"]}],
				"relations": [{"node1":"Ann","node2":"Bob","type":"knows"}]
			}
		}`},
	} {
		if err := NewClient(srv.URL).InitializeByKB(context.Background(), "kb-1", &tc.config); err != nil {
			t.Fatal(err)
		}
		var want any
		if err := json.Unmarshal([]byte(tc.want), &want); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("body = %v, want %v", got, want)
		}
	}
}

func TestOllamaModelCalls(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/initialization/ollama/models":
			_, _ = io.WriteString(w, `{"success":true,"data":{"models":[{"name":"llama3:latest","size":5}]}}`)
		case "/api/v1/initialization/ollama/models/check":
			_, _ = io.WriteString(w, `{"success":true,"data":{"models":{"llama3":true}}}`)
		case "/api/v1/initialization/ollama/models/download":
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["modelName"] != "llama3" {
				t.Errorf("download body = %v, %v", body, err)
			}
			_, _ = io.WriteString(w,
				`{"success":true,"data":{"taskId":"t-1","modelName":"llama3","status":"pending","progress":0}}`)
		}
	}))
	defer srv.Close()
	c, ctx := NewClient(srv.URL), context.Background()

	if models, err := c.ListOllamaModels(ctx); err != nil || len(models) != 1 || models[0].Name != "llama3:latest" {
		t.Errorf("list = %v, %v", models, err)
	}
	if found, err := c.CheckOllamaModels(ctx, []string{"llama3"}); err != nil || !found["llama3"] {
		t.Errorf("check = %v, %v", found, err)
	}
	task, err := c.DownloadOllamaModel(ctx, "llama3")
	if err != nil || task.ID != "t-1" || task.ModelName != "llama3" || task.Status != "pending" {
		t.Errorf("download = %+v, %v", task, err)
	}
}

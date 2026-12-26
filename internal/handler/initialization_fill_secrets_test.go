package handler

import (
	"context"
	"errors"
	"testing"

	"github.com/jrmatherly/ai-kb/internal/types"
	"github.com/jrmatherly/ai-kb/internal/types/interfaces"
)

// stubFillSecretsModelService only implements GetModelByID; every other
// ModelService call panics via the nil interface embedding. Keeps the test
// focused on fillSecretsFromStoredModel's branching logic.
type stubFillSecretsModelService struct {
	interfaces.ModelService
	getModelByID func(ctx context.Context, id string) (*types.Model, error)
}

func (s *stubFillSecretsModelService) GetModelByID(ctx context.Context, id string) (*types.Model, error) {
	return s.getModelByID(ctx, id)
}

func TestFillSecretsFromStoredModel_FillsExtraConfig(t *testing.T) {
	stored := &types.Model{
		Parameters: types.ModelParameters{
			BaseURL:   "https://models.example/v1",
			APIKey:    "sk-stored",
			AppSecret: "app-secret-stored",
			ExtraConfig: map[string]string{
				"thinking_control": "none",
				"api_version":      "2024-10-21",
			},
		},
	}
	h := &InitializationHandler{
		modelService: &stubFillSecretsModelService{
			getModelByID: func(context.Context, string) (*types.Model, error) { return stored, nil },
		},
	}
	req := &ModelTestRequest{ModelID: "m-1", BaseURL: "https://models.example/v1"}

	if err := h.fillSecretsFromStoredModel(context.Background(), req, types.ModelTypeRerank); err != nil {
		t.Fatal(err)
	}

	if req.APIKey != "sk-stored" || req.AppSecret != "app-secret-stored" {
		t.Fatalf("secrets not filled from stored model: apiKey=%q appSecret=%q", req.APIKey, req.AppSecret)
	}
	if req.ExtraConfig == nil {
		t.Fatalf("ExtraConfig not filled from stored model: got nil, want thinking_control/api_version")
	}
	if req.ExtraConfig["thinking_control"] != "none" || req.ExtraConfig["api_version"] != "2024-10-21" {
		t.Fatalf("ExtraConfig contents wrong: %v", req.ExtraConfig)
	}
}

// TestFillSecretsFromStoredModel_RequestExtraConfigWins: when the caller
// actively sends an extraConfig payload (user editing the form), the stored
// one must not overwrite it - same precedence as the secret fields.
func TestFillSecretsFromStoredModel_RequestExtraConfigWins(t *testing.T) {
	stored := &types.Model{
		Parameters: types.ModelParameters{
			ExtraConfig: map[string]string{"thinking_control": "none"},
		},
	}
	h := &InitializationHandler{
		modelService: &stubFillSecretsModelService{
			getModelByID: func(context.Context, string) (*types.Model, error) { return stored, nil },
		},
	}
	req := &ModelTestRequest{
		ModelID:     "m-1",
		APIKey:      "sk-typed",
		AppSecret:   "app-typed",
		ExtraConfig: map[string]string{"thinking_control": "enabled"},
	}

	if err := h.fillSecretsFromStoredModel(context.Background(), req, types.ModelTypeRerank); err != nil {
		t.Fatal(err)
	}

	if req.ExtraConfig["thinking_control"] != "enabled" {
		t.Fatalf("request ExtraConfig overwritten: %v", req.ExtraConfig)
	}
	if req.APIKey != "sk-typed" || req.AppSecret != "app-typed" {
		t.Fatalf("request secrets overwritten: %q %q", req.APIKey, req.AppSecret)
	}
}

// TestFillSecretsFromStoredModel_SecretsStillFilledWithoutExtraConfig:
// regression guard for the early-return - a request that already carries
// both secrets but no extraConfig must still pick up the stored
// extraConfig (this is the exact #3057 scenario: the frontend "test"
// button only sends modelId).
func TestFillSecretsFromStoredModel_SecretsStillFilledWithoutExtraConfig(t *testing.T) {
	stored := &types.Model{
		Parameters: types.ModelParameters{
			APIKey:      "sk-stored",
			AppSecret:   "app-secret-stored",
			ExtraConfig: map[string]string{"remote_model_name": "gpt-x"},
		},
	}
	h := &InitializationHandler{
		modelService: &stubFillSecretsModelService{
			getModelByID: func(context.Context, string) (*types.Model, error) { return stored, nil },
		},
	}
	req := &ModelTestRequest{ModelID: "m-1", APIKey: "sk-typed", AppSecret: "app-typed"}

	if err := h.fillSecretsFromStoredModel(context.Background(), req, types.ModelTypeRerank); err != nil {
		t.Fatal(err)
	}

	if req.ExtraConfig == nil || req.ExtraConfig["remote_model_name"] != "gpt-x" {
		t.Fatalf("ExtraConfig not filled when secrets were provided: %v", req.ExtraConfig)
	}
}

func TestFillSecretsFromStoredModel_NoModelIDNoop(t *testing.T) {
	h := &InitializationHandler{
		modelService: &stubFillSecretsModelService{
			getModelByID: func(context.Context, string) (*types.Model, error) {
				t.Fatal("GetModelByID must not be called without a model id")
				return nil, nil
			},
		},
	}
	req := &ModelTestRequest{}

	if err := h.fillSecretsFromStoredModel(context.Background(), req, types.ModelTypeRerank); err != nil {
		t.Fatal(err)
	}

	if req.ExtraConfig != nil {
		t.Fatalf("ExtraConfig changed without model id: %v", req.ExtraConfig)
	}
}

func TestFillSecretsFromStoredModel_ModelNotFoundNoop(t *testing.T) {
	h := &InitializationHandler{
		modelService: &stubFillSecretsModelService{
			getModelByID: func(context.Context, string) (*types.Model, error) {
				return nil, errors.New("not found")
			},
		},
	}
	req := &ModelTestRequest{ModelID: "missing"}

	if err := h.fillSecretsFromStoredModel(context.Background(), req, types.ModelTypeRerank); err != nil {
		t.Fatal(err)
	}

	if req.ExtraConfig != nil {
		t.Fatalf("ExtraConfig changed on model lookup failure: %v", req.ExtraConfig)
	}
}

func TestFillSecretsFromStoredModel_BoundToServer(t *testing.T) {
	const home = "https://models.example/v1"
	type params = types.ModelParameters
	secretExtra := map[string]string{"secret_key": "stored", "region": "r"}
	for name, tc := range map[string]struct {
		stored   params
		req      ModelTestRequest
		wantErr  bool
		wantKey  string
		wantSent bool // stored AppSecret and secret extra reach the request
	}{
		"same server": {
			stored:  params{BaseURL: home, APIKey: "stored", AppSecret: "stored", ExtraConfig: secretExtra},
			req:     ModelTestRequest{BaseURL: "https://models.example/v2"},
			wantKey: "stored", wantSent: true,
		},
		"other server, own key": {
			stored:  params{BaseURL: home, APIKey: "stored", AppSecret: "stored", ExtraConfig: secretExtra},
			req:     ModelTestRequest{BaseURL: "https://other.example", APIKey: "typed"},
			wantKey: "typed",
		},
		"other server, only an app secret stored": {
			stored: params{BaseURL: home, AppSecret: "stored"},
			req:    ModelTestRequest{BaseURL: "https://other.example"}, wantErr: true,
		},
		"other server, only a secret extra stored": {
			stored: params{BaseURL: home, ExtraConfig: secretExtra},
			req:    ModelTestRequest{BaseURL: "https://other.example"}, wantErr: true,
		},
		"other server, nothing secret stored": {
			stored: params{BaseURL: home, ExtraConfig: map[string]string{"region": "r"}},
			req:    ModelTestRequest{BaseURL: "https://other.example"},
		},
		"stored row uses the vendor default": {
			stored:  params{Provider: "deepseek", APIKey: "stored", AppSecret: "stored", ExtraConfig: secretExtra},
			req:     ModelTestRequest{Provider: "deepseek", BaseURL: "https://api.deepseek.com/v1"},
			wantKey: "stored", wantSent: true,
		},
		// Its rerank SDK ignores the base URL, but a chat call on the row does not.
		"fixed-host vendor, other base URL": {
			stored:  params{Provider: "lkeap", BaseURL: "https://lkeap.tencentcloudapi.com", APIKey: "stored"},
			req:     ModelTestRequest{Provider: "lkeap", BaseURL: "https://other.example"},
			wantErr: true,
		},
		// The LKEAP SDK calls Tencent whatever the base URL says.
		"switch to a vendor with a fixed host": {
			stored: params{Provider: "generic", BaseURL: home, APIKey: "stored"},
			req:    ModelTestRequest{Provider: "LKEAP", BaseURL: home, AppSecret: "typed"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := &InitializationHandler{modelService: &stubFillSecretsModelService{
				getModelByID: func(context.Context, string) (*types.Model, error) {
					return &types.Model{Type: types.ModelTypeRerank, Parameters: tc.stored}, nil
				},
			}}
			req := tc.req
			req.ModelID = "m-1"
			err := h.fillSecretsFromStoredModel(context.Background(), &req, types.ModelTypeRerank)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, want error = %v", err, tc.wantErr)
			}
			if req.APIKey != tc.wantKey {
				t.Errorf("APIKey = %q, want %q", req.APIKey, tc.wantKey)
			}
			if got := req.AppSecret == "stored"; got != tc.wantSent {
				t.Errorf("stored AppSecret filled = %v, want %v", got, tc.wantSent)
			}
			if got := req.ExtraConfig["secret_key"] == "stored"; got != tc.wantSent {
				t.Errorf("stored secret extra filled = %v, want %v", got, tc.wantSent)
			}
		})
	}
}

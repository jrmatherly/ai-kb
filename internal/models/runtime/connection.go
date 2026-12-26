package runtime

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/jrmatherly/ai-kb/internal/models/api"
	"github.com/jrmatherly/ai-kb/internal/models/api/tencentlkeap"
	"github.com/jrmatherly/ai-kb/internal/models/providers"
	"github.com/jrmatherly/ai-kb/internal/types"
)

// Connection contains only one configured model's credentials and transport
// settings. It is never cached in the provider registry or model catalog.
type Connection struct {
	ModelID     string
	Credentials api.Credentials
	Headers     map[string]string
	Extra       map[string]string
	Client      *http.Client
}

// ProviderID is the vendor a model row resolves to: the named one in any
// spelling, or for a legacy row without a name the one its URL points at.
func ProviderID(provider, baseURL string) string {
	return Default().selectProvider(provider, baseURL).ID
}

// ServerURL is the address a model row's credentials are sent to.
func ServerURL(provider, baseURL string, kind types.ModelType) string {
	v := Default().selectProvider(provider, baseURL)
	if kind == types.ModelTypeRerank && v.RerankAPI == api.RerankTencentLKEAP {
		// Its SDK calls a fixed host and ignores the row's base URL.
		return "https://" + tencentlkeap.LKEAPRerankEndpoint
	}
	return BaseURL(provider, baseURL, kind)
}

// BaseURL is a model row's own base URL, or its vendor's default without one.
func BaseURL(provider, baseURL string, kind types.ModelType) string {
	if strings.TrimSpace(baseURL) != "" {
		return baseURL
	}
	return Default().selectProvider(provider, baseURL).GetDefaultURL(kind)
}

// Endpoint assembles authentication, headers and vendor endpoint routing for
// every capability. Protocol clients receive the result without knowing vendors.
func (r *Resolved) Endpoint(kind types.ModelType, c Connection) (api.Endpoint, error) {
	v := r.Vendor
	creds := c.Credentials
	ownURL := v.OwnsURL(r.BaseURL)
	if creds.APIKey == "" && ownURL {
		creds.APIKey = v.DefaultAPIKey
	}
	protocol := v.API
	label := strings.ToLower(string(kind))
	if kind == types.ModelTypeKnowledgeQA || kind == types.ModelTypeVLLM {
		protocol, label = r.API, "provider"
	}
	if v.AuthStyleFor(protocol) == providers.AuthSigned {
		if !ownURL {
			return api.Endpoint{}, fmt.Errorf(
				"%s %s: credentials are only sent to the provider's own address", v.Name, label)
		}
		if creds.AppID == "" {
			return api.Endpoint{}, fmt.Errorf("%s %s: AppID is required", v.Name, label)
		}
		if creds.AppSecret == "" {
			return api.Endpoint{}, fmt.Errorf("%s %s: AppSecret is required", v.Name, label)
		}
	} else if v.RequiresAuth && protocol == api.APIAnthropicMessages &&
		(kind == types.ModelTypeKnowledgeQA || kind == types.ModelTypeVLLM) && strings.TrimSpace(creds.APIKey) == "" {
		return api.Endpoint{}, fmt.Errorf("%s provider: API key is required", v.Name)
	}
	layers := []map[string]string{v.Headers, c.Headers}
	if ownURL {
		layers = []map[string]string{v.Headers, v.DeploymentHeaders, c.Headers}
	}
	headers := map[string]string{}
	for _, layer := range layers {
		for k, val := range layer {
			// Canonical, so that a later layer replaces an earlier one's
			// header whatever its spelling.
			headers[http.CanonicalHeaderKey(k)] = val
		}
	}
	ep := api.Endpoint{
		BaseURL: r.BaseURL, Model: r.RemoteModel, ModelID: c.ModelID,
		Auth: v.AuthFunc(protocol, creds), Headers: headers, Client: c.Client,
	}
	if v.Endpoint != nil {
		req := providers.EndpointRequest{
			BaseURL:   r.BaseURL,
			Model:     r.RemoteModel,
			ModelType: kind,
			API:       protocol,
			Extra:     c.Extra,
		}
		if kind == types.ModelTypeEmbedding {
			req.EmbeddingAPI = r.EmbeddingAPI
		}
		// Preserve historical rerank hook input; its routing uses ModelType.
		if kind == types.ModelTypeRerank {
			req.API = ""
		}
		if url, query := v.Endpoint(req); url != "" {
			ep.URL, ep.Query = url, query
		}
	}
	return ep, nil
}

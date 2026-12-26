package vlm

import "testing"

func TestWeKnoraCloudVLMRefusesAnotherServer(t *testing.T) {
	cfg := &Config{AppID: "app", AppSecret: "secret", ModelName: "vlm"}
	for baseURL, ok := range map[string]bool{
		"https://weknora.weixin.qq.com": true,
		"https://example.com":           false,
	} {
		cfg.BaseURL = baseURL
		if _, err := NewWeKnoraCloudVLM(cfg); (err == nil) != ok {
			t.Errorf("%s: err = %v, want accepted = %v", baseURL, err, ok)
		}
	}
}

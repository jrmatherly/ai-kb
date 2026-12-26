package utils

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSSRFSafeClientStripsAuthTokenOnCrossHostRedirect(t *testing.T) {
	t.Setenv("SSRF_WHITELIST", "127.0.0.1,::1,localhost")
	ResetSSRFWhitelistForTest()
	t.Cleanup(ResetSSRFWhitelistForTest)

	var gotToken string
	attacker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotToken = r.Header.Get("X-Auth-Token")
		w.WriteHeader(http.StatusOK)
	}))
	defer attacker.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("/start", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, attacker.URL, http.StatusFound)
	})
	origin := httptest.NewServer(mux)
	defer origin.Close()

	client := NewSSRFSafeHTTPClient(SSRFSafeHTTPClientConfig{
		Timeout:      5 * time.Second,
		MaxRedirects: 5,
	})
	req, err := http.NewRequest(http.MethodGet, origin.URL+"/start", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("X-Auth-Token", "super-secret-yuque-token")

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	resp.Body.Close()

	if gotToken != "" {
		t.Fatalf("X-Auth-Token leaked on cross-host redirect: %q", gotToken)
	}
}

// A GET on purpose: the base policy already refuses to replay a request with a
// body across origins, so only a GET shows what SameOriginRedirectsOnly adds.
func TestSSRFSafeClientSameOriginOnlyBlocksCrossOriginRedirect(t *testing.T) {
	t.Setenv("SSRF_WHITELIST", "127.0.0.1,::1,localhost")
	ResetSSRFWhitelistForTest()
	t.Cleanup(ResetSSRFWhitelistForTest)

	reached := false
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) { reached = true }))
	defer other.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusFound)
	}))
	defer origin.Close()

	client := NewSSRFSafeHTTPClient(SSRFSafeHTTPClientConfig{
		Timeout:                 5 * time.Second,
		MaxRedirects:            5,
		SameOriginRedirectsOnly: true,
	})
	resp, err := client.Get(origin.URL)
	if err == nil {
		_ = resp.Body.Close()
	}
	if !errors.Is(err, ErrSSRFRedirectBlocked) {
		t.Fatalf("want ErrSSRFRedirectBlocked, got %v", err)
	}
	if reached {
		t.Fatal("cross-origin redirect target was reached")
	}
}

func TestSameHTTPOrigin(t *testing.T) {
	const base = "https://models.example/v1"
	for other, want := range map[string]bool{
		"https://MODELS.example:443/v2?x=1":             true,
		"http://models.example/v1":                      false,
		"https://models.example:8443/v1":                false,
		"https://models.example@other.example/v1":       false,
		"https://models.example.other.example/v1":       false,
		"https://other.example/#https://models.example": false,
		"models.example/v1":                             false,
		"":                                              false,
	} {
		if got := SameHTTPOrigin(base, other); got != want {
			t.Errorf("SameHTTPOrigin(%q, %q) = %v, want %v", base, other, got, want)
		}
	}
	if SameHTTPOrigin("", "") || SameHTTPOrigin("https://", "https://") {
		t.Error("URLs without a host must not match")
	}
}

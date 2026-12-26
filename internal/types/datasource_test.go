package types

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jrmatherly/ai-kb/internal/utils"
	"github.com/stretchr/testify/assert"
)

func TestDataSourceConfig_ToJSON_EncryptsStringCredentials(t *testing.T) {
	withAESKey(t, testAESKey32)
	cfg := &DataSourceConfig{
		Type: "github",
		Credentials: map[string]interface{}{
			"token":           "ghp-real-secret",
			"client_secret":   "cs-real-secret",
			"refresh_count":   42,   // non-string, must pass through untouched
			"refresh_enabled": true, // non-string, must pass through untouched
		},
		Settings: map[string]interface{}{"branch": "main"},
	}
	blob, err := cfg.ToJSON()
	assert.NoError(t, err)
	s := string(blob)

	// Plaintext secrets must not appear in the persisted JSON.
	assert.NotContains(t, s, "ghp-real-secret")
	assert.NotContains(t, s, "cs-real-secret")

	// String credentials are encrypted with the enc:v1: prefix.
	var raw map[string]json.RawMessage
	assert.NoError(t, json.Unmarshal(blob, &raw))
	var creds map[string]interface{}
	assert.NoError(t, json.Unmarshal(raw["credentials"], &creds))
	assert.True(t, strings.HasPrefix(creds["token"].(string), "enc:v1:"))
	assert.True(t, strings.HasPrefix(creds["client_secret"].(string), "enc:v1:"))

	// Non-string credentials survive verbatim (some connectors persist
	// integers / bools alongside the secrets - refresh_count and friends).
	assert.EqualValues(t, 42, creds["refresh_count"])
	assert.EqualValues(t, true, creds["refresh_enabled"])

	// In-memory caller's map must not be mutated.
	assert.Equal(t, "ghp-real-secret", cfg.Credentials["token"])
	assert.Equal(t, "cs-real-secret", cfg.Credentials["client_secret"])
}

func TestDataSourceConfig_ToJSON_PassthroughWhenNoKey(t *testing.T) {
	withAESKey(t, "")
	cfg := &DataSourceConfig{
		Credentials: map[string]interface{}{"token": "plain-token"},
	}
	blob, err := cfg.ToJSON()
	assert.NoError(t, err)
	assert.Contains(t, string(blob), "plain-token")
}

func TestDataSource_ParseConfig_Roundtrip(t *testing.T) {
	withAESKey(t, testAESKey32)
	original := &DataSourceConfig{
		Type: "notion",
		Credentials: map[string]interface{}{
			"token":   "ntn-roundtrip",
			"team_id": "team-public-id",
		},
		ResourceIDs: []string{"page-1"},
	}
	blob, err := original.ToJSON()
	assert.NoError(t, err)

	ds := &DataSource{Config: blob}
	parsed, err := ds.ParseConfig()
	assert.NoError(t, err)
	assert.Equal(t, "ntn-roundtrip", parsed.Credentials["token"])
	assert.Equal(t, "team-public-id", parsed.Credentials["team_id"])
	assert.Equal(t, []string{"page-1"}, parsed.ResourceIDs)
}

func TestDataSource_ParseConfig_LegacyPlaintext(t *testing.T) {
	// Rows persisted before encryption was wired in have no enc:v1: prefix -
	// DecryptStoredSecret returns them verbatim. Historical data must
	// keep working without an offline migration.
	withAESKey(t, testAESKey32)
	legacy := JSON([]byte(`{"type":"github","credentials":{"token":"legacy-plain"}}`))
	ds := &DataSource{Config: legacy}
	parsed, err := ds.ParseConfig()
	assert.NoError(t, err)
	assert.Equal(t, "legacy-plain", parsed.Credentials["token"])
}

func TestDataSource_ParseConfig_MissingKeyDegradesGracefully(t *testing.T) {
	// Encrypt with key, drop the key, then load. ParseConfig must succeed
	// so the data source row is still visible - the credential blanks
	// out so HasCredentials() returns false and the UI shows
	// "not configured". A loud Scan failure would break the whole list.
	withAESKey(t, testAESKey32)
	cfg := &DataSourceConfig{
		Type: "github",
		Credentials: map[string]interface{}{
			"token":         "secret",
			"refresh_count": 42, // non-string survives regardless
		},
		ResourceIDs: []string{"repo-1"},
	}
	blob, err := cfg.ToJSON()
	assert.NoError(t, err)

	withAESKey(t, "")
	ds := &DataSource{Config: blob}
	parsed, err := ds.ParseConfig()
	assert.NoError(t, err)
	assert.Equal(t, "", parsed.Credentials["token"], "encrypted credential must blank out, not leak ciphertext")
	assert.EqualValues(t, 42, parsed.Credentials["refresh_count"], "non-string credentials unaffected")
	assert.Equal(t, []string{"repo-1"}, parsed.ResourceIDs, "non-credential config survives")
	assert.False(t, parsed.HasCredentials() && parsed.Credentials["token"] != "",
		"HasCredentials should not report a usable credential when decrypt failed")
}

func TestDataSourceConfig_HasConfiguredCredentials_RSS(t *testing.T) {
	feedOnly := DataSourceConfig{
		Credentials: map[string]interface{}{
			"feed_urls": "https://example.com/feed.xml",
		},
	}
	assert.False(t, feedOnly.HasConfiguredCredentials(ConnectorTypeRSS))
	assert.True(t, feedOnly.HasCredentials())

	withAuth := DataSourceConfig{
		Credentials: map[string]interface{}{
			"feed_urls":    "https://example.com/feed.xml",
			"auth_headers": "Authorization: Bearer x",
		},
	}
	assert.True(t, withAuth.HasConfiguredCredentials(ConnectorTypeRSS))

	t.Run("strip feed_urls", func(t *testing.T) {
		cfg := feedOnly
		cfg.StripNonSecretCredentials(ConnectorTypeRSS)
		assert.Nil(t, cfg.Credentials)
		assert.False(t, cfg.HasCredentials())
	})
}

// TestSubtreeChildID_MatchesPrefix locks the producer/consumer contract: a child
// ID built by SubtreeChildID must start with the parent's SubtreeChildPrefix
// (what the sweep queries), and the prefix must not match a sibling node whose
// external_id merely shares a leading substring.
func TestSubtreeChildID_MatchesPrefix(t *testing.T) {
	parent := "node123"
	prefix := SubtreeChildPrefix(parent)
	assert.Equal(t, "node123#", prefix)

	fileChild := SubtreeChildID(parent, "file", "tokABC")
	imageChild := SubtreeChildID(parent, "image", "tokXYZ")
	assert.Equal(t, "node123#file#tokABC", fileChild)
	assert.Equal(t, "node123#image#tokXYZ", imageChild)

	// Every child of this node is swept by the prefix.
	assert.True(t, strings.HasPrefix(fileChild, prefix))
	assert.True(t, strings.HasPrefix(imageChild, prefix))

	// A sibling node "node1234" (shares the "node123" leading substring but is a
	// different node) must NOT be caught by node123's prefix - the '#' guards it.
	sibling := SubtreeChildID("node1234", "file", "tokABC")
	assert.False(t, strings.HasPrefix(sibling, prefix),
		"sibling node whose id shares a leading substring must not match the prefix")
}

func TestSubtreeParentID(t *testing.T) {
	for _, tc := range []struct {
		id, parent string
		ok         bool
	}{
		{id: SubtreeChildID("node123", "file", "tokABC"), parent: "node123", ok: true},
		{id: SubtreeChildID("a#b", "image", "tok"), parent: "a#b", ok: true},
		{id: "seafile:repo:/docs/a.md#old.md"},
		{id: "node123"},
		{id: "node123##tok"},
		{id: "node123#file#"},
		{id: "#file#tok"},
	} {
		parent, ok := SubtreeParentID(tc.id)
		assert.Equal(t, tc.ok, ok, tc.id)
		assert.Equal(t, tc.parent, parent, tc.id)
	}
}

func TestDataSourceConfigImportable(t *testing.T) {
	cfg := &DataSourceConfig{Imports: utils.ImportCapabilities{Audio: true}}
	assert.True(t, cfg.Importable("docs/a.md"))
	assert.False(t, cfg.Importable("docs/Shot.PNG"))
	assert.True(t, cfg.Importable("talk.mp3"))
	assert.False(t, cfg.Importable("LICENSE"), "a dotless name has no importable extension")
	assert.False(t, (*DataSourceConfig)(nil).Importable("a.md"))
}

func TestSyncCursorImportsRoundTripAndOmitWhenNil(t *testing.T) {
	raw, _ := json.Marshal(SyncCursor{})
	assert.NotContains(t, string(raw), "imports")
	c := SyncCursor{Imports: &utils.ImportCapabilities{Images: true}}
	raw, _ = json.Marshal(c)
	assert.Contains(t, string(raw), `"imports":{"images":true,"audio":false}`)
	var back SyncCursor
	assert.NoError(t, json.Unmarshal(raw, &back))
	assert.Equal(t, c.Imports, back.Imports)
}

func TestKnowledgeBaseImportCapabilities(t *testing.T) {
	kb := &KnowledgeBase{VLMConfig: VLMConfig{Enabled: true, ModelID: "m"}}
	assert.Equal(t, utils.ImportCapabilities{Images: true}, kb.ImportCapabilities())
	assert.Equal(t, utils.ImportCapabilities{}, (*KnowledgeBase)(nil).ImportCapabilities())
}

func TestSyncCursorRecordedImports(t *testing.T) {
	images := utils.ImportCapabilities{Images: true}
	var unset *SyncCursor
	assert.Equal(t, utils.AllImportCapabilities, unset.RecordedImports())
	assert.Equal(t, utils.AllImportCapabilities, (&SyncCursor{}).RecordedImports())
	assert.Equal(t, images, (&SyncCursor{Imports: &images}).RecordedImports())
}

func TestCredentialsLeaveServer(t *testing.T) {
	type object = map[string]interface{}
	const a, b = "https://a.example", "https://b.example"
	feeds := func(urls string) object { return object{"feed_urls": urls} }
	base := func(url string) object { return object{"base_url": url} }
	headers, password := object{"auth_headers": "A: b"}, object{"password": "p"}
	for _, tc := range []struct {
		name, kind string
		creds      object
		from, to   object
		want       bool
	}{
		{"rss path", ConnectorTypeRSS, headers, feeds(a + "/1"), feeds(a + "/2"), false},
		{"rss feed removed", ConnectorTypeRSS, headers, feeds(a + "\n" + b), feeds(b), false},
		{"rss server added", ConnectorTypeRSS, headers, feeds(a), feeds(a + "," + b), true},
		{
			"rss older row", ConnectorTypeRSS,
			object{"auth_headers": "A: b", "feed_urls": a},
			nil, feeds(a), false,
		},
		{"rss without headers", ConnectorTypeRSS, nil, feeds(a), feeds(b), false},
		{"notion default to other", ConnectorTypeNotion, object{"api_key": "k"}, nil, base(b), true},
		{"confluence scheme added", ConnectorTypeConfluence, password, base("a.example"), base(a + "/wiki"), false},
		{"confluence downgrade", ConnectorTypeConfluence, password, base("a.example"), base("http://a.example"), true},
		{
			"confluence address in the credentials", ConnectorTypeConfluence,
			object{"password": "p", "base_url": a},
			base(a), base(b), false,
		},
		{"gitlab ignores settings", ConnectorTypeGitLab, object{"access_token": "t"}, nil, base(b), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stored := DataSourceConfig{Credentials: tc.creds, Settings: tc.from}
			if got := stored.CredentialsLeaveServer(DataSourceConfig{Settings: tc.to}, tc.kind); got != tc.want {
				t.Fatalf("CredentialsLeaveServer = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCredentialsLeaveServerIgnoresRemovedFeeds(t *testing.T) {
	feeds := func(url string) map[string]interface{} { return map[string]interface{}{"feed_urls": url} }
	stored := DataSourceConfig{
		Credentials: map[string]interface{}{"auth_headers": "A: b"}, Settings: feeds("https://b.example/1"),
		ResourceIDs: []string{"https://a.example/1"},
	}
	if !stored.CredentialsLeaveServer(DataSourceConfig{Settings: feeds("https://a.example/1")}, ConnectorTypeRSS) {
		t.Fatal("a feed that is only still selected does not get the headers, so adding it back is a move")
	}
}

func TestHasUnusableServer(t *testing.T) {
	for _, tc := range []struct {
		kind, key, address string
		want               bool
	}{
		{ConnectorTypeRSS, "feed_urls", "https://a.example/1\nb.example/2", true},
		{ConnectorTypeRSS, "feed_urls", "a.example:8080/1", true},
		{ConnectorTypeRSS, "feed_urls", "https://a.example/1,http://b.example/2", false},
		{ConnectorTypeRSS, "feed_urls", " https://a.example/my feed.xml \r\n\n", false},
		{ConnectorTypeNotion, "base_url", "a.example", true},
		{ConnectorTypeNotion, "base_url", "", false},
		{ConnectorTypeConfluence, "base_url", "a.example/wiki", false},
	} {
		c := DataSourceConfig{Settings: map[string]interface{}{tc.key: tc.address}}
		if got := c.HasUnusableServer(tc.kind); got != tc.want {
			t.Errorf("HasUnusableServer(%s, %q) = %v, want %v", tc.kind, tc.address, got, tc.want)
		}
	}
}

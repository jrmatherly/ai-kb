package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jrmatherly/ai-kb/internal/datasource"
	"github.com/jrmatherly/ai-kb/internal/datasource/connector/confluence"
	"github.com/jrmatherly/ai-kb/internal/datasource/connector/notion"
	"github.com/jrmatherly/ai-kb/internal/datasource/connector/rss"
	"github.com/jrmatherly/ai-kb/internal/types"
	"github.com/jrmatherly/ai-kb/internal/utils"
)

// Stored credentials stay with the server they were entered for, and a request
// to that server still carries them.
func TestUpdateDataSourceKeepsCredentialsWithTheirServer(t *testing.T) {
	utils.SetSSRFWhitelistFromRaw("127.0.0.1")
	t.Cleanup(utils.ResetSSRFWhitelistForTest)
	type object = map[string]any
	const secret = "stored-secret"

	// server answers 404 and counts the requests that carry the secret.
	server := func(t *testing.T) (string, *atomic.Int32) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, password, _ := r.BasicAuth()
			if password == secret || strings.Contains(r.Header.Get("Authorization")+r.Header.Get("X-Key"), secret) {
				hits.Add(1)
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		t.Cleanup(srv.Close)
		return srv.URL, &hits
	}

	for _, tc := range []struct {
		name, kind string
		creds      object
		settings   func(url string) object
	}{
		{
			"notion", types.ConnectorTypeNotion,
			object{"api_key": secret},
			func(url string) object { return object{"base_url": url} },
		},
		{
			"rss", types.ConnectorTypeRSS,
			object{"auth_headers": "X-Key: " + secret},
			func(url string) object { return object{"feed_urls": url} },
		},
		{
			"confluence", types.ConnectorTypeConfluence,
			object{"username": "u", "password": secret},
			func(url string) object { return object{"base_url": url} },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			oldURL, oldHits := server(t)
			newURL, newHits := server(t)
			f := newSQLiteDataSourceDeleteFixture(t)
			registry := datasource.NewConnectorRegistry()
			require.NoError(t, registry.Register(notion.NewConnector()))
			require.NoError(t, registry.Register(rss.NewConnector()))
			require.NoError(t, registry.Register(confluence.NewConnector()))
			svc := &DataSourceService{
				dsRepo: f.dsRepo, scheduler: f.scheduler, connectorRegistry: registry,
				kbService: &processSyncKBService{
					kb: &types.KnowledgeBase{ID: f.ds.KnowledgeBaseID, TenantID: f.ds.TenantID},
				},
			}
			row := func(creds object, settings object) *types.DataSource {
				ds := *f.ds
				ds.Type = tc.kind
				blob, err := json.Marshal(object{"type": tc.kind, "credentials": creds, "settings": settings})
				require.NoError(t, err)
				ds.Config = blob
				return &ds
			}
			require.NoError(t, f.dsRepo.Update(ctx, row(tc.creds, tc.settings(oldURL))))
			configured := func() bool {
				ds, err := f.dsRepo.FindByID(ctx, f.ds.ID)
				require.NoError(t, err)
				cfg, err := ds.ParseConfig()
				require.NoError(t, err)
				return cfg.HasConfiguredCredentials(tc.kind)
			}

			// The stub refuses the check, which shows that it was asked with the key.
			_, err := svc.UpdateDataSource(ctx, row(nil, tc.settings(oldURL+"/other-path")))
			require.Error(t, err)
			require.Positive(t, oldHits.Load())
			require.True(t, configured())

			if tc.kind != types.ConnectorTypeConfluence { // reads it as https
				_, err = svc.UpdateDataSource(ctx, row(nil, tc.settings("feeds.example.test/x")))
				require.ErrorContains(t, err, "http://")
				require.True(t, configured(), "a typo must not cost the credentials")
			}

			_, err = svc.UpdateDataSource(ctx, row(nil, tc.settings(newURL)))
			require.NoError(t, err, "nothing is left to check")
			require.Zero(t, newHits.Load())
			require.False(t, configured())
		})
	}
}

func TestUpdateDataSourceRefusesAnotherType(t *testing.T) {
	f := newSQLiteDataSourceDeleteFixture(t)
	svc := &DataSourceService{dsRepo: f.dsRepo, scheduler: f.scheduler}
	ds := *f.ds
	ds.Type = types.ConnectorTypeConfluence
	_, err := svc.UpdateDataSource(context.Background(), &ds)
	require.ErrorContains(t, err, "type is not allowed")
}

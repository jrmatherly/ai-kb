package modelcmd

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jrmatherly/ai-kb/cli/internal/cmdutil"
	"github.com/jrmatherly/ai-kb/cli/internal/iostreams"
	sdk "github.com/jrmatherly/ai-kb/client"
)

// fakeUpdateSvc scripts GetModel (fetch baseline) and captures the
// UpdateModelRequest so tests can assert the surgical overlay.
type fakeUpdateSvc struct {
	cur    *sdk.Model
	gotReq *sdk.UpdateModelRequest
	gotID  string
	gotKey string
	// dropsKey answers the update as the server does after a server change.
	dropsKey bool
}

func (f *fakeUpdateSvc) GetModel(_ context.Context, _ string) (*sdk.Model, error) {
	return f.cur, nil
}

func (f *fakeUpdateSvc) UpdateModel(_ context.Context, id string, req *sdk.UpdateModelRequest) (*sdk.Model, error) {
	f.gotID = id
	f.gotReq = req
	return &sdk.Model{
		ID: id, Name: req.Name, DisplayName: req.DisplayName, Parameters: req.Parameters,
		Credentials: map[string]sdk.ModelCredentialStatus{"api_key": {Configured: !f.dropsKey}},
	}, nil
}

func (f *fakeUpdateSvc) UpdateModelCredentials(
	_ context.Context, _ string, req *sdk.UpdateModelCredentialsRequest,
) error {
	f.gotKey = req.APIKey
	return nil
}

func baseModel() *sdk.Model {
	return &sdk.Model{
		ID: "mdl_x", Name: "keep-name", DisplayName: "old", Description: "olddesc",
		Parameters:  sdk.ModelParameters{"base_url": "http://old", "provider": "generic"},
		Credentials: map[string]sdk.ModelCredentialStatus{"api_key": {Configured: true}, "app_secret": {}},
		IsDefault:   false,
	}
}

// TestModelUpdate_SurgicalOverlay: only touched fields change; the rest (name,
// description, existing params) round-trip from the fetched baseline.
func TestModelUpdate_SurgicalOverlay(t *testing.T) {
	_, _ = iostreams.SetForTest(t)
	svc := &fakeUpdateSvc{cur: baseModel()}
	opts := &UpdateOptions{DisplayName: "new-display", flags: modelUpdateFlags{displayName: true}}
	require.NoError(t, runUpdate(context.Background(), opts, &cmdutil.FormatOptions{Mode: cmdutil.FormatJSON}, svc, "mdl_x", nil))

	require.NotNil(t, svc.gotReq)
	assert.Equal(t, "mdl_x", svc.gotID, "id preserved (in-place update)")
	assert.Equal(t, "new-display", svc.gotReq.DisplayName, "display-name overlaid")
	assert.Equal(t, "keep-name", svc.gotReq.Name, "untouched name round-trips")
	assert.Equal(t, "olddesc", svc.gotReq.Description, "untouched description round-trips")
	assert.Equal(t, "http://old", svc.gotReq.Parameters["base_url"], "untouched params round-trip")
	assert.Empty(t, svc.gotKey, "no key is sent when not rotating")
	assert.Nil(t, svc.gotReq.IsDefault, "an untouched default is not sent")

	for _, def := range []bool{true, false} {
		opts := &UpdateOptions{Default: def, flags: modelUpdateFlags{def: true}}
		require.NoError(t, runUpdate(context.Background(), opts, &cmdutil.FormatOptions{}, svc, "mdl_x", nil))
		require.NotNil(t, svc.gotReq.IsDefault)
		assert.Equal(t, def, *svc.gotReq.IsDefault)
	}
}

// TestModelUpdate_RotateKeyAndBaseURL: the update ignores an api_key in its
// parameters, so the key from stdin goes to the credentials route.
func TestModelUpdate_RotateKeyAndBaseURL(t *testing.T) {
	out, errOut := iostreams.SetForTest(t)
	svc := &fakeUpdateSvc{cur: baseModel(), dropsKey: true}
	opts := &UpdateOptions{
		BaseURL: "http://new", APIKeyStdin: true,
		StdinReader: strings.NewReader("NEW-KEY\n"),
		flags:       modelUpdateFlags{baseURL: true},
	}
	require.NoError(t, runUpdate(context.Background(), opts, &cmdutil.FormatOptions{Mode: cmdutil.FormatJSON}, svc, "mdl_x", nil))
	assert.Equal(t, "http://new", svc.gotReq.Parameters["base_url"])
	assert.Equal(t, "NEW-KEY", svc.gotKey, "rotated key read from stdin")
	assert.NotContains(t, svc.gotReq.Parameters, "api_key")
	assert.Contains(t, out.String(), `"api_key":{"configured":true}`)
	assert.Empty(t, errOut.String())
}

// TestModelUpdate_WarnsWhenKeyIsRemoved: moving to another server without a
// new key leaves the model without one.
func TestModelUpdate_WarnsWhenKeyIsRemoved(t *testing.T) {
	_, errOut := iostreams.SetForTest(t)
	svc := &fakeUpdateSvc{cur: baseModel(), dropsKey: true}
	opts := &UpdateOptions{BaseURL: "http://new", flags: modelUpdateFlags{baseURL: true}}
	require.NoError(t, runUpdate(context.Background(), opts, &cmdutil.FormatOptions{}, svc, "mdl_x", nil))
	assert.Contains(t, errOut.String(), "stored api_key belongs to the old server")
	assert.NotContains(t, errOut.String(), "app_secret")

	// A new API key does not replace the second secret some providers need.
	_, errOut = iostreams.SetForTest(t)
	svc.cur.Credentials["app_secret"] = sdk.ModelCredentialStatus{Configured: true}
	opts.APIKeyStdin, opts.StdinReader = true, strings.NewReader("NEW-KEY")
	require.NoError(t, runUpdate(context.Background(), opts, &cmdutil.FormatOptions{}, svc, "mdl_x", nil))
	assert.NotContains(t, errOut.String(), "api_key")
	assert.Contains(t, errOut.String(), "stored app_secret belongs to the old server")
}

// TestModelUpdate_RequiresAtLeastOneFlag: a bare `model update <id>` is rejected
// before any network call, matching agent update.
func TestModelUpdate_RequiresAtLeastOneFlag(t *testing.T) {
	assert.False(t, modelUpdateHasFlag(&UpdateOptions{}))
	assert.True(t, modelUpdateHasFlag(&UpdateOptions{flags: modelUpdateFlags{displayName: true}}))
	assert.True(t, modelUpdateHasFlag(&UpdateOptions{APIKeyStdin: true}))
	assert.True(t, modelUpdateHasFlag(&UpdateOptions{Params: []string{"k=v"}}))
}

// TestModelUpdate_DryRunShowsOnlySetFlags: a plan with "default": false would
// announce that the default is unset.
func TestModelUpdate_DryRunShowsOnlySetFlags(t *testing.T) {
	plan := func(flags ...string) string {
		out, _ := iostreams.SetForTest(t)
		args := append([]string{"mdl_x", "--dry-run", "--format", "json"}, flags...)
		require.NoError(t, withRootHarnessModel(NewCmdUpdate(modelDryRunFactory(t)), args...).Execute())
		return out.String()
	}
	assert.NotContains(t, plan("--display-name", "n"), `"default"`)
	assert.Contains(t, plan("--default=false"), `"default":false`)
}

// TestModelUpdate_RefusesSecretParams: the server ignores secrets in an update.
func TestModelUpdate_RefusesSecretParams(t *testing.T) {
	for _, name := range []string{"api_key", "app_secret"} {
		_, _ = iostreams.SetForTest(t)
		err := withRootHarnessModel(NewCmdUpdate(modelDryRunFactory(t)), "mdl_x", "--param", name+"=k", "-y").Execute()
		assert.ErrorContains(t, err, name)
	}
}

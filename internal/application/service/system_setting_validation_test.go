package service

import (
	"context"
	"testing"

	"github.com/jrmatherly/ai-kb/internal/models/limiter"
	"github.com/jrmatherly/ai-kb/internal/sandbox"
	"github.com/jrmatherly/ai-kb/internal/types"
	"github.com/jrmatherly/ai-kb/internal/types/interfaces"
	"github.com/jrmatherly/ai-kb/internal/utils"
	"github.com/stretchr/testify/require"
)

func TestValidateWorkerConcurrencyMinimums(t *testing.T) {
	tests := []struct {
		name    string
		key     string
		value   any
		wantErr bool
	}{
		{name: "core zero", key: "asynq.core_concurrency", value: 0, wantErr: true},
		{name: "core minimum", key: "asynq.core_concurrency", value: 1},
		{name: "postprocess minimum", key: "asynq.postprocess_concurrency", value: 1},
		{name: "enrichment minimum", key: "asynq.enrichment_concurrency", value: 1},
		{name: "maintenance minimum", key: "asynq.maintenance_concurrency", value: 1},
		{name: "shared minimum", key: "asynq.shared_concurrency", value: 1},
		{name: "wiki zero", key: "asynq.wiki_concurrency", value: 0, wantErr: true},
		{name: "wiki minimum", key: "asynq.wiki_concurrency", value: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateRegistryEntry(tt.key, tt.value)
			if tt.wantErr && err == nil {
				t.Fatal("expected validation error")
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("unexpected validation error: %v", err)
			}
		})
	}
}

type registrationSettingRepo struct {
	interfaces.SystemSettingRepository
	row *types.SystemSetting
}

func (r *registrationSettingRepo) Get(_ context.Context, key string) (*types.SystemSetting, error) {
	if r.row == nil || r.row.Key != key {
		return nil, nil
	}
	return r.row, nil
}

func (r *registrationSettingRepo) Upsert(_ context.Context, row *types.SystemSetting) error {
	r.row = row
	return nil
}

func (r *registrationSettingRepo) List(context.Context) ([]*types.SystemSetting, error) {
	return []*types.SystemSetting{r.row}, nil
}

func (r *registrationSettingRepo) Delete(context.Context, string) (bool, error) {
	deleted := r.row != nil
	r.row = nil
	return deleted, nil
}

func TestPrivateEndpointsSettingReachesTheSwitch(t *testing.T) {
	const key = sandbox.PrivateEndpointsSettingKey
	sandbox.ClearPrivateEndpointsOverride()
	t.Cleanup(sandbox.ClearPrivateEndpointsOverride)
	t.Setenv(sandbox.PrivateEndpointsEnv, "")
	repo := &registrationSettingRepo{}
	newService := func() *systemSettingService {
		return &systemSettingService{
			repo: repo, cache: make(map[string]*types.SystemSetting), instanceID: "test-instance",
		}
	}
	svc := newService()
	ctx := context.WithValue(context.Background(), types.UserIDContextKey, "system-admin")

	shown, err := svc.Get(ctx, key)
	require.NoError(t, err)
	require.JSONEq(t, "false", string(shown.Value), "off by default")

	_, err = svc.Update(ctx, key, true)
	require.NoError(t, err)
	require.True(t, sandbox.PrivateEndpointsAllowed())

	t.Setenv(sandbox.PrivateEndpointsEnv, "true")
	_, err = svc.Update(ctx, key, false)
	require.NoError(t, err)
	require.False(t, sandbox.PrivateEndpointsAllowed(), "a stored off wins over the environment")
	storedOff := repo.row

	// A restart. preload also pushes three other settings to process globals.
	t.Cleanup(sandbox.ClearDockerBackendEnabledOverride)
	t.Cleanup(utils.ResetSSRFWhitelistForTest)
	t.Cleanup(func() { limiter.SetGlobalLimit(0) })
	sandbox.ClearPrivateEndpointsOverride()
	newService().preload(ctx)
	require.False(t, sandbox.PrivateEndpointsAllowed(), "a stored off survives a restart")

	require.NoError(t, svc.Reset(ctx, key))
	require.True(t, sandbox.PrivateEndpointsAllowed(), "reset falls back to the environment")

	// Another replica stored the value and announced it.
	repo.row = storedOff
	svc.reload(ctx, key)
	require.False(t, sandbox.PrivateEndpointsAllowed())
}

func TestValidateRegistrationModes(t *testing.T) {
	svc := &systemSettingService{repo: &registrationSettingRepo{}, cache: make(map[string]*types.SystemSetting)}
	ctx := context.WithValue(context.Background(), types.UserIDContextKey, "system-admin")
	for _, mode := range []string{"self_serve", "invite_register", "invite_only"} {
		row, err := svc.Update(ctx, "auth.registration_mode", mode)
		if err != nil {
			t.Fatalf("mode %q rejected: %v", mode, err)
		}
		if len(row.Enum) != 3 || svc.GetString(ctx, "auth.registration_mode", "", "") != mode {
			t.Fatalf("saved mode %q must be effective and expose all three choices", mode)
		}
	}
	if _, err := svc.Update(ctx, "auth.registration_mode", "unknown"); err == nil {
		t.Fatal("unknown registration mode accepted")
	}
}

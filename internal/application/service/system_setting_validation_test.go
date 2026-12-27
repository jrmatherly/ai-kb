package service

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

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
	newService().preloadWithRetry(ctx, time.Millisecond)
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

type flakySettingRepo struct {
	registrationSettingRepo
	failures int
	// duringList runs after the rows are read, like a concurrent request.
	duringList func()
}

func (r *flakySettingRepo) List(ctx context.Context) ([]*types.SystemSetting, error) {
	if r.failures > 0 {
		r.failures--
		return nil, errors.New("database is starting")
	}
	rows, err := r.registrationSettingRepo.List(ctx)
	if r.duringList != nil {
		r.duringList()
	}
	return rows, err
}

func TestPreloadRetriesUntilTheDatabaseAnswers(t *testing.T) {
	const key = sandbox.PrivateEndpointsSettingKey
	sandbox.ClearPrivateEndpointsOverride()
	t.Cleanup(sandbox.ClearPrivateEndpointsOverride)
	t.Cleanup(sandbox.ClearDockerBackendEnabledOverride)
	t.Cleanup(utils.ResetSSRFWhitelistForTest)
	t.Cleanup(func() { limiter.SetGlobalLimit(0) })
	t.Setenv(sandbox.PrivateEndpointsEnv, "true")
	repo := &flakySettingRepo{failures: 2}
	repo.row = &types.SystemSetting{Key: key, Value: types.JSON("false"), LastModifiedBy: "system-admin"}
	svc := &systemSettingService{repo: repo, cache: make(map[string]*types.SystemSetting), instanceID: "test-instance"}

	svc.preloadWithRetry(t.Context(), time.Millisecond)

	require.False(t, sandbox.PrivateEndpointsAllowed(), "the stored off applies once the database answers")
}

// The rows that preload read can be out of date by the time it stores them.
func TestPreloadKeepsConcurrentChanges(t *testing.T) {
	const key = sandbox.PrivateEndpointsSettingKey
	ctx := context.WithValue(context.Background(), types.UserIDContextKey, "system-admin")
	stored := func(value string) *types.SystemSetting {
		return &types.SystemSetting{Key: key, Value: types.JSON(value), LastModifiedBy: "system-admin"}
	}
	for _, tc := range []struct {
		name   string
		cached *types.SystemSetting
		row    *types.SystemSetting
		during func(*systemSettingService) error
		want   bool
	}{
		{"saved during the read", nil, stored("true"), func(s *systemSettingService) error {
			_, err := s.Update(ctx, key, false)
			return err
		}, false},
		{"reset during the read", nil, stored("true"), func(s *systemSettingService) error {
			return s.Reset(ctx, key)
		}, false},
		{"reset on another replica during the read", nil, stored("true"), func(s *systemSettingService) error {
			_, err := s.repo.Delete(ctx, key)
			s.reload(ctx, key)
			return err
		}, false},
		{"older value from a failed attempt", stored("true"), stored("false"), nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sandbox.ClearPrivateEndpointsOverride()
			t.Cleanup(sandbox.ClearPrivateEndpointsOverride)
			t.Cleanup(sandbox.ClearDockerBackendEnabledOverride)
			t.Cleanup(utils.ResetSSRFWhitelistForTest)
			t.Cleanup(func() { limiter.SetGlobalLimit(0) })
			t.Setenv(sandbox.PrivateEndpointsEnv, "")
			repo := &flakySettingRepo{}
			repo.row = tc.row
			svc := &systemSettingService{
				repo: repo, cache: make(map[string]*types.SystemSetting), instanceID: "test-instance",
			}
			if tc.cached != nil {
				svc.cache[key] = tc.cached
			}
			if tc.during != nil {
				repo.duringList = func() { require.NoError(t, tc.during(svc)) }
			}

			svc.preloadWithRetry(t.Context(), time.Millisecond)

			require.Equal(t, tc.want, sandbox.PrivateEndpointsAllowed())
		})
	}
}

func TestNewServiceRetriesTheStartupLoad(t *testing.T) {
	sandbox.ClearPrivateEndpointsOverride()
	t.Cleanup(sandbox.ClearPrivateEndpointsOverride)
	t.Cleanup(sandbox.ClearDockerBackendEnabledOverride)
	t.Cleanup(utils.ResetSSRFWhitelistForTest)
	t.Cleanup(func() { limiter.SetGlobalLimit(0) })
	t.Setenv(sandbox.PrivateEndpointsEnv, "true")
	synctest.Test(t, func(t *testing.T) {
		repo := &flakySettingRepo{failures: 2}
		repo.row = &types.SystemSetting{
			Key: sandbox.PrivateEndpointsSettingKey, Value: types.JSON("false"), LastModifiedBy: "system-admin",
		}
		NewSystemSettingService(repo, nil, nil, nil)
		time.Sleep(4 * time.Second)
		synctest.Wait()
		require.False(t, sandbox.PrivateEndpointsAllowed())
	})
}

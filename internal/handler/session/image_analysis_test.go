package session

import (
	"context"
	"errors"
	"testing"

	"github.com/jrmatherly/ai-kb/internal/event"
	"github.com/jrmatherly/ai-kb/internal/models/vlm"
	"github.com/jrmatherly/ai-kb/internal/types"
	"github.com/jrmatherly/ai-kb/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type analysisModels struct {
	interfaces.ModelService
	predictErr error
	loadErr    error
}

func (m *analysisModels) GetVLMModel(context.Context, string) (vlm.VLM, error) { return m, m.loadErr }
func (m *analysisModels) GetModelName() string                                 { return "vision" }
func (m *analysisModels) GetModelID() string                                   { return "vision" }
func (m *analysisModels) Predict(context.Context, [][]byte, string) (string, error) {
	return "a red square", m.predictErr
}

func TestImageAnalysisStepReportsFailure(t *testing.T) {
	const picture = "data:image/png;base64,AAAA"
	for _, tc := range []struct {
		name    string
		models  analysisModels
		data    string
		success bool
		caption string
	}{
		{"analyzed", analysisModels{}, picture, true, "a red square"},
		{"model refuses", analysisModels{predictErr: errors.New("no image input")}, picture, false, ""},
		{"model cannot be loaded", analysisModels{loadErr: errors.New("deleted")}, picture, false, ""},
		{"broken picture", analysisModels{}, "data:image/png;base64,%%", false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bus := event.NewEventBus()
			var got event.AgentToolResultData
			bus.On(event.EventAgentToolResult, func(_ context.Context, evt event.Event) error {
				got = evt.Data.(event.AgentToolResultData)
				return nil
			})
			reqCtx := &qaRequestContext{
				images:      []ImageAttachment{{Data: tc.data}},
				customAgent: &types.CustomAgent{Config: types.CustomAgentConfig{VLMModelID: "vision"}},
			}
			h := &Handler{modelService: &tc.models}
			h.runVLMAnalysisIfNeeded(&sseStreamContext{eventBus: bus, asyncCtx: t.Context()}, reqCtx, qaModeAgent)
			require.Equal(t, "image_analysis", got.ToolName)
			require.Equal(t, tc.success, got.Success)
			require.Equal(t, tc.success, got.Error == "")
			require.Equal(t, tc.caption, reqCtx.images[0].Caption)
		})
	}
}

// Pre-uploaded pictures arrive as a URL only: any analysis of them ran at upload.
func TestImageAnalysisStepSkipsPreUploadedPictures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		images []ImageAttachment
		steps  int
	}{
		{"pre-uploaded only", []ImageAttachment{{URL: "local://a.png"}}, 0},
		{"with an inline picture", []ImageAttachment{{URL: "local://a.png"}, {Data: "data:image/png;base64,AAAA"}}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bus := event.NewEventBus()
			steps := 0
			count := func(context.Context, event.Event) error { steps++; return nil }
			bus.On(event.EventAgentToolCall, count)
			bus.On(event.EventAgentToolResult, count)
			reqCtx := &qaRequestContext{
				images:      tc.images,
				customAgent: &types.CustomAgent{Config: types.CustomAgentConfig{VLMModelID: "vision"}},
			}
			h := &Handler{modelService: &analysisModels{}}
			h.runVLMAnalysisIfNeeded(&sseStreamContext{eventBus: bus, asyncCtx: t.Context()}, reqCtx, qaModeAgent)
			require.Equal(t, tc.steps, steps)
		})
	}
}

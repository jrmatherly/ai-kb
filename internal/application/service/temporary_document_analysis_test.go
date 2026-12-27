package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	chatpipeline "github.com/jrmatherly/ai-kb/internal/application/service/chat_pipeline"
	"github.com/jrmatherly/ai-kb/internal/event"
	"github.com/jrmatherly/ai-kb/internal/models/vlm"
	"github.com/jrmatherly/ai-kb/internal/types"
	"github.com/jrmatherly/ai-kb/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type pictureFiles struct{ interfaces.FileService }

func (pictureFiles) GetFile(context.Context, string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader([]byte("picture"))), nil
}

type unloadableVLMService struct{ stubModelService }

func (*unloadableVLMService) GetVLMModel(context.Context, string) (vlm.VLM, error) {
	return nil, errors.New("model was deleted")
}

func TestParseRecordsFailedPictureAnalysis(t *testing.T) {
	svc := &temporaryDocumentService{fileService: pictureFiles{}, modelService: &unloadableVLMService{}}
	_, _, metadata, err := svc.parse(t.Context(), &types.TemporaryDocument{
		FileName: "a.png", FileType: ".png", ProcessingOptions: types.JSON(`{"vlm_model_id":"vision"}`),
	})
	require.NoError(t, err)
	require.Equal(t, "failed", metadata["image_understanding"])
}

// scriptedVLM answers OCR per picture, refuses pictures it does not know, and
// captions separately.
type scriptedVLM struct {
	ocr        map[string]string
	caption    string
	captionErr error
}

func (m *scriptedVLM) GetModelName() string { return "vision" }
func (m *scriptedVLM) GetModelID() string   { return "vision" }
func (m *scriptedVLM) Predict(_ context.Context, images [][]byte, prompt string) (string, error) {
	if strings.Contains(prompt, "description of the main content") {
		return m.caption, m.captionErr
	}
	reply, ok := m.ocr[string(images[0])]
	if !ok {
		return "", errors.New("model refused the image")
	}
	return reply, nil
}

func TestImageAnalysisReportsOnlyUnreadPictures(t *testing.T) {
	enough := "Invoice 4711 for twelve chairs and three tables, delivered to the main office"
	refused := errors.New("model refused the image")
	text := func(reply string) map[string]string { return map[string]string{"a": reply} }
	scan := [][]byte{[]byte("a"), []byte("b")}
	for _, tc := range []struct {
		name   string
		ext    string
		pages  [][]byte
		parsed string
		model  scriptedVLM
		failed bool
	}{
		{"parser engine read the picture", ".png", nil, enough, scriptedVLM{captionErr: refused}, false},
		{"picture with enough text", ".png", nil, "", scriptedVLM{ocr: text(enough), captionErr: refused}, false},
		{"caption makes up for OCR", ".png", nil, "", scriptedVLM{caption: "a red square"}, false},
		{"picture refused", ".png", nil, "", scriptedVLM{captionErr: refused}, true},
		{"picture without an answer", ".png", nil, "", scriptedVLM{ocr: text("No text content.")}, true},
		{"little text, no caption", ".png", nil, "", scriptedVLM{ocr: text("EXIT"), captionErr: refused}, true},
		{"scan with a blank page", ".pdf", scan, "", scriptedVLM{ocr: map[string]string{"a": enough, "b": ""}}, false},
		{"scan with a refused page", ".pdf", scan, "", scriptedVLM{ocr: text(enough)}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &temporaryDocumentService{modelService: &fakeVLMModelService{model: &tc.model}}
			options := types.TemporaryDocumentCreateOptions{VLMModelID: "vision", ImageUnderstanding: true}
			_, err := svc.applyImageUnderstanding(t.Context(), tc.ext, options, []byte("a"), tc.pages, tc.parsed)
			require.Equal(t, tc.failed, err != nil, "%v", err)
		})
	}
}

func TestResolveForPromptMarksUnreadPictures(t *testing.T) {
	document := func(id, metadata, refs string) *types.TemporaryDocument {
		return &types.TemporaryDocument{
			ID: id, TenantID: 7, SessionID: "s1", FileName: id + ".png", FileType: ".png",
			Status: types.TemporaryDocumentStatusReady, ExpiresAt: time.Now().Add(time.Hour),
			Metadata: types.JSON(metadata), ImageRefs: types.JSON(refs),
		}
	}
	svc := &temporaryDocumentService{repo: &forkAccessDocRepo{docs: []*types.TemporaryDocument{
		document("read", `{"image_understanding":"vlm"}`, `[{"url":"local://1.png"}]`),
		document("failed", `{"image_understanding":"failed"}`, `[{"url":"local://2.png"}]`),
		document("not-stored", `{"image_understanding":"failed"}`, `[]`),
	}}}

	result, err := svc.ResolveForPrompt(t.Context(), 7, "s1", []string{"read", "failed", "not-stored"}, "what is this?")

	require.NoError(t, err)
	require.Equal(t, []bool{false, true, true}, []bool{
		result.Attachments[0].ImagesUnread, result.Attachments[1].ImagesUnread, result.Attachments[2].ImagesUnread,
	})
	require.Equal(t, []bool{true, true, false}, []bool{
		result.Attachments[0].ImagesAttached, result.Attachments[1].ImagesAttached,
		result.Attachments[2].ImagesAttached,
	})
	stored, err := json.Marshal(result.Attachments)
	require.NoError(t, err)
	require.NotContains(t, string(stored), "Images", "a later turn must not report the failure again")
}

// understandStage stands in for the query understanding stage, which sends the
// pictures to the vision model again.
type understandStage struct{ description string }

func (*understandStage) ActivationEvents() []types.EventType {
	return []types.EventType{types.QUERY_UNDERSTAND}
}

func (s *understandStage) OnEvent(
	_ context.Context, _ types.EventType, cm *types.ChatManage, next func() *chatpipeline.PluginError,
) *chatpipeline.PluginError {
	cm.ImageDescription = s.description
	return next()
}

func TestKnowledgeQAReportsPicturesNobodyRead(t *testing.T) {
	for description, steps := range map[string]int{"": 1, "a red square": 0} {
		events := chatpipeline.NewEventManager()
		events.Register(&understandStage{description: description})
		bus := event.NewEventBus()
		reported := 0
		bus.On(event.EventAgentToolResult, func(_ context.Context, evt event.Event) error {
			if evt.Data.(event.AgentToolResultData).ToolName == "image_analysis" {
				reported++
			}
			return nil
		})
		cm := &types.ChatManage{
			PipelineRequest: types.PipelineRequest{
				SessionID:   "s1",
				Attachments: types.MessageAttachments{{ImagesUnread: true, ImagesAttached: true}},
			},
			PipelineContext: types.PipelineContext{EventBus: bus.AsEventBusInterface()},
		}
		svc := &sessionService{eventManager: events}
		require.NoError(t, svc.KnowledgeQAByEvent(t.Context(), cm, []types.EventType{types.QUERY_UNDERSTAND}))
		require.Equal(t, steps, reported, "description %q", description)
	}
}

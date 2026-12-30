package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jrmatherly/ai-kb/internal/agent/tools"
	chatpipeline "github.com/jrmatherly/ai-kb/internal/application/service/chat_pipeline"
	"github.com/jrmatherly/ai-kb/internal/config"
	"github.com/jrmatherly/ai-kb/internal/event"
	"github.com/jrmatherly/ai-kb/internal/infrastructure/docparser"
	"github.com/jrmatherly/ai-kb/internal/models/chat"
	"github.com/jrmatherly/ai-kb/internal/models/rerank"
	"github.com/jrmatherly/ai-kb/internal/models/vlm"
	"github.com/jrmatherly/ai-kb/internal/types"
	"github.com/jrmatherly/ai-kb/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type pictureFiles struct{ interfaces.FileService }

func (pictureFiles) GetFile(context.Context, string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader([]byte("picture"))), nil
}

func (pictureFiles) SaveBytes(_ context.Context, data []byte, _ uint64, _ string, _ bool) (string, error) {
	return "local://" + string(data) + ".jpg", nil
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
	scan := []types.ImageRef{{ImageData: []byte("a")}, {ImageData: []byte("b")}}
	for _, tc := range []struct {
		name   string
		ext    string
		pages  []types.ImageRef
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
		{"parser found too little", ".png", nil, "EXIT", scriptedVLM{captionErr: refused}, true},
		{
			"scan with an unusable page", ".pdf", scan, "",
			scriptedVLM{ocr: map[string]string{"a": enough, "b": "###"}},
			true,
		},
		{"scan without any text", ".pdf", scan, "", scriptedVLM{ocr: map[string]string{"a": "", "b": ""}}, true},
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
		document("partly", `{"image_understanding":"failed"}`, `[{"url":"local://3.png"},{"url":""}]`),
	}}}

	result, err := svc.ResolveForPrompt(t.Context(), 7, "s1",
		[]string{"read", "failed", "not-stored", "partly"}, "what is this?")

	require.NoError(t, err)
	require.Equal(t, []bool{false, true, true}, []bool{
		result.Attachments[0].ImagesUnread, result.Attachments[1].ImagesUnread, result.Attachments[2].ImagesUnread,
	})
	require.Equal(t, []bool{true, true, false}, []bool{
		result.Attachments[0].ImagesAttached, result.Attachments[1].ImagesAttached,
		result.Attachments[2].ImagesAttached,
	})
	require.False(t, result.Attachments[3].ImagesAttached)
	require.Equal(t, 1, result.Attachments[3].ImagesSent)
	require.True(t, result.Attachments[0].ImagesRead)
	require.False(t, result.Attachments[1].ImagesRead)
	stored, err := json.Marshal(result.Attachments)
	require.NoError(t, err)
	require.NotContains(t, string(stored), "Images", "a later turn must not report the failure again")
}

func TestPicturesCovered(t *testing.T) {
	enough := "Invoice 4711 for twelve chairs and three tables"
	for _, tc := range []struct {
		name, fileType, metadata, content string
		want                              bool
	}{
		{"vision model read it", ".png", `{"image_understanding":"vlm"}`, "a cat", true},
		{"parser engine read it", ".png", `{}`, "![a](x)" + enough, true},
		{"nobody read it", ".png", `{}`, "![a](x)", false},
		{"document text says nothing about its pictures", ".pdf", `{}`, enough, false},
	} {
		document := &types.TemporaryDocument{
			FileType: tc.fileType, Metadata: types.JSON(tc.metadata), Content: tc.content,
		}
		require.Equal(t, tc.want, picturesCovered(document), tc.name)
	}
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
	for _, tc := range []struct {
		description string
		vision      bool
		steps       int
		inline      bool
	}{{"", false, 1, false}, {"a red square", false, 0, false}, {"", true, 0, false}, {"", false, 1, true}} {
		events := chatpipeline.NewEventManager()
		events.Register(&understandStage{description: tc.description})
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
				SessionID: "s1", ChatModelSupportsVision: tc.vision,
				Attachments: types.MessageAttachments{{ImagesUnread: true, ImagesAttached: true}},
			},
			PipelineContext: types.PipelineContext{EventBus: bus.AsEventBusInterface()},
		}
		if tc.inline {
			cm.Attachments, cm.Images, cm.VLMModelID = nil, []string{"data:"}, "vision"
		}
		svc := &sessionService{eventManager: events}
		require.NoError(t, svc.KnowledgeQAByEvent(t.Context(), cm,
			[]types.EventType{types.QUERY_UNDERSTAND, types.CHUNK_MERGE}))
		require.Equal(t, tc.steps, reported, "%+v", tc)
	}
}

type noProviders struct {
	interfaces.WebSearchProviderRepository
}

func (noProviders) GetDefault(context.Context, uint64) (*types.WebSearchProviderEntity, error) {
	return nil, nil
}

// idleEngine and idleAnswer stand in for the calls that send the pictures.
type idleEngine struct {
	interfaces.AgentEngine
	refuses bool
}

func (e idleEngine) Execute(
	ctx context.Context, _, _, _ string, _ []chat.Message, _ ...[]string,
) (*types.AgentState, error) {
	if e.refuses {
		types.NotifyImagesRefused(ctx)
	}
	return nil, nil
}

type idleAnswer struct{ refuses bool }

func (idleAnswer) ActivationEvents() []types.EventType {
	return []types.EventType{types.CHAT_COMPLETION_STREAM}
}

func (a idleAnswer) OnEvent(
	ctx context.Context, _ types.EventType, _ *types.ChatManage, next func() *chatpipeline.PluginError,
) *chatpipeline.PluginError {
	if a.refuses {
		types.NotifyImagesRefused(ctx)
	}
	return next()
}

type idleAgents struct {
	*agentService
	refuses bool
}

func (a idleAgents) CreateAgentEngine(
	context.Context, *types.AgentConfig, chat.Chat, rerank.Reranker, *event.EventBus, string, string,
) (interfaces.AgentEngine, error) {
	return idleEngine{refuses: a.refuses}, nil
}

func TestTurnReportsUnreadPicturesUnlessTheChatModelSeesThem(t *testing.T) {
	uploaded := types.MessageAttachments{{ImagesUnread: true, ImagesSent: 1, ImagesAttached: true}}
	for _, tc := range []struct {
		vision, refuses, reported bool
		attachments               types.MessageAttachments
	}{
		{vision: false, reported: true, attachments: uploaded},
		{vision: true, reported: false, attachments: uploaded},
		{vision: true, refuses: true, reported: true, attachments: uploaded},
		{vision: true, refuses: true, reported: true}, // an inline picture
	} {
		events := chatpipeline.NewEventManager()
		events.Register(idleAnswer{refuses: tc.refuses})
		svc := &sessionService{
			cfg: &config.Config{Conversation: &config.ConversationConfig{Summary: &config.SummaryConfig{}}},
			modelService: &stubModelService{chatModel: &captureChatModel{}, modelsByID: map[string]*types.Model{
				"m": {
					ID: "m", Type: types.ModelTypeKnowledgeQA,
					Parameters: types.ModelParameters{SupportsVision: tc.vision},
				},
			}},
			eventManager:          events,
			webSearchProviderRepo: noProviders{},
			agentService:          idleAgents{&agentService{}, tc.refuses},
		}
		for name, run := range map[string]func(context.Context, *types.QARequest, *event.EventBus) error{
			"quick answer": svc.KnowledgeQA, "agent": svc.AgentQA,
		} {
			bus := event.NewEventBus()
			reported := 0
			bus.On(event.EventAgentToolResult, func(context.Context, event.Event) error { reported++; return nil })
			ctx := context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7))
			req := &types.QARequest{
				Session:     &types.Session{ID: "s1", TenantID: 7},
				Query:       "what is this?",
				ImageURLs:   []string{"local://a.png"},
				Attachments: tc.attachments,
				CustomAgent: &types.CustomAgent{ID: "a", TenantID: 7, Config: types.CustomAgentConfig{
					ModelID: "m", KBSelectionMode: "none", AllowedTools: []string{tools.ToolThinking},
				}},
			}
			require.NoError(t, run(ctx, req, bus), name)
			require.Equal(t, tc.reported, reported == 1, "%s, %+v: %d reports", name, tc, reported)
			require.LessOrEqual(t, reported, 1)
		}
	}
}

type scanReader struct {
	interfaces.DocumentReader
	pages []string
}

func (r scanReader) Read(context.Context, *types.ReadRequest) (*types.ReadResult, error) {
	refs := make([]types.ImageRef, 0, len(r.pages))
	content := ""
	for i, page := range r.pages {
		ref := fmt.Sprintf("images/scan_page_%d.jpg", i+1)
		refs = append(refs, types.ImageRef{OriginalRef: ref, ImageData: []byte(page)})
		content += "![](" + ref + ")\n\n"
	}
	return &types.ReadResult{
		MarkdownContent: content, ImageRefs: refs, Metadata: map[string]string{"image_source_type": "scanned_pdf"},
	}, nil
}

func TestParseRecordsPagesBeyondTheOCRLimit(t *testing.T) {
	page := "Invoice 4711 for twelve chairs and three tables, delivered to the main office"
	readable := scriptedVLM{ocr: map[string]string{"a": page}}
	blank := scriptedVLM{ocr: map[string]string{"a": "No text content."}}
	t.Setenv("AIKB_CHAT_ATTACHMENT_OCR_MAX_PAGES", "")
	for _, tc := range []struct {
		name        string
		options     string
		model       scriptedVLM
		read, total int
		covered     bool
	}{
		{"limit below the page count", `{"image_understanding":true,"ocr_max_pages":2}`, readable, 2, 10, true},
		{"limit equals the page count", `{"image_understanding":true,"ocr_max_pages":10}`, readable, 0, 0, true},
		{"default limit", `{"image_understanding":true}`, readable, 8, 10, true},
		{"scans are not read", `{"ocr_max_pages":2}`, readable, 0, 10, false},
		{"pages without text", `{"image_understanding":true}`, blank, 8, 10, false},
		{"pages without text, scans are not read", `{"image_understanding":false}`, blank, 0, 10, false},
		{"no page could be read", `{"image_understanding":true,"ocr_max_pages":2}`, scriptedVLM{}, 0, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			options := `{"vlm_model_id":"v",` + tc.options[1:]
			svc := &temporaryDocumentService{
				fileService: pictureFiles{}, modelService: &fakeVLMModelService{model: &tc.model},
				documentReader: scanReader{pages: slices.Repeat([]string{"a"}, 10)},
			}
			_, _, metadata, err := svc.parse(t.Context(), &types.TemporaryDocument{
				FileName: "scan.pdf", FileType: ".pdf", ProcessingOptions: types.JSON(options),
			})
			require.NoError(t, err)
			stored, err := json.Marshal(metadata)
			require.NoError(t, err)

			svc.repo = &forkAccessDocRepo{docs: []*types.TemporaryDocument{{
				ID: "scan", TenantID: 7, SessionID: "s1", FileType: ".pdf", Metadata: types.JSON(stored),
				Status: types.TemporaryDocumentStatusReady, ExpiresAt: time.Now().Add(time.Hour),
			}}}
			result, err := svc.ResolveForPrompt(t.Context(), 7, "s1", []string{"scan"}, "how much?")
			require.NoError(t, err)
			require.Equal(t, tc.read, result.Attachments[0].OCRPagesRead)
			require.Equal(t, tc.total, result.Attachments[0].OCRPagesTotal)
			require.Equal(t, tc.covered, result.Attachments[0].ImagesRead)
		})
	}
}

func TestParseMarksABlankPageOfAFullScan(t *testing.T) {
	model := scriptedVLM{ocr: map[string]string{"one": "Rent is 900 a month.", "two": "No text content."}}
	svc := &temporaryDocumentService{
		fileService: pictureFiles{}, modelService: &fakeVLMModelService{model: &model},
		documentReader: scanReader{pages: []string{"one", "two"}},
	}
	content, _, _, err := svc.parse(t.Context(), &types.TemporaryDocument{
		FileName: "scan.pdf", FileType: ".pdf",
		ProcessingOptions: types.JSON(`{"vlm_model_id":"v","image_understanding":true}`),
	})
	require.NoError(t, err)
	require.Equal(t, "![](images/scan_page_1.jpg)\n\nRent is 900 a month.\n\n![](images/scan_page_2.jpg)\n\n"+
		noTextOnPage, content)
}

// mixedReader answers like docreader does for a PDF with text pages, scanned
// pages and a figure.
type mixedReader struct {
	interfaces.DocumentReader
	sourceType string
}

var mixedPDFText = strings.TrimSpace(strings.Repeat("The lease starts in March and runs for two years. ", 5))

func (r mixedReader) Read(context.Context, *types.ReadRequest) (*types.ReadResult, error) {
	ref := func(name, data string) types.ImageRef {
		return types.ImageRef{
			Filename: name, OriginalRef: "images/" + name, MimeType: "image/jpeg",
			ImageData: []byte(data), IsOriginal: true,
		}
	}
	return &types.ReadResult{
		MarkdownContent: mixedPDFText + "\n\n![a (1)_page_2.jpg](images/a (1)_page_2.jpg)\n\nSigned by both sides." +
			"\n\n![a (1)_p3_img1.jpg](images/a (1)_p3_img1.jpg)\n\n![a (1)_page_4.jpg](images/a (1)_page_4.jpg)",
		ImageRefs: []types.ImageRef{
			ref("a (1)_page_2.jpg", "two"), ref("a (1)_page_4.jpg", "four"), ref("a (1)_p3_img1.jpg", "figure"),
		},
		Metadata: map[string]string{"image_source_type": r.sourceType},
	}, nil
}

func TestParseReadsTheScannedPagesOfAPDFWithText(t *testing.T) {
	model := scriptedVLM{ocr: map[string]string{"two": "Rent is 900 a month.", "four": "Annex: house rules."}}
	refusesSecond := scriptedVLM{ocr: map[string]string{"two": "Rent is 900 a month."}}
	saysNoText := scriptedVLM{ocr: map[string]string{"two": "No text content."}}
	saysBlank := scriptedVLM{ocr: map[string]string{"two": "No text content.", "four": "No text"}}
	emptyReplies := scriptedVLM{ocr: map[string]string{"two": "", "four": ""}}
	for _, tc := range []struct {
		name          string
		sourceType    string
		options       string
		model         scriptedVLM
		two, four     string
		understanding string
		read, total   string
	}{
		{
			name: "every scanned page", sourceType: "scanned_pdf", options: `"image_understanding":true`, model: model,
			two: "\n\nRent is 900 a month.", four: "\n\nAnnex: house rules.",
		},
		{
			name: "page limit", sourceType: "scanned_pdf", options: `"image_understanding":true,"ocr_max_pages":1`,
			model: model, two: "\n\nRent is 900 a month.", read: "1", total: "2",
		},
		{
			name: "a page was refused", sourceType: "scanned_pdf", options: `"image_understanding":true`,
			model: refusesSecond, two: "\n\nRent is 900 a month.", understanding: "failed",
		},
		{
			name: "blank pages", sourceType: "scanned_pdf", options: `"image_understanding":true`, model: saysBlank,
			two: "\n\n" + noTextOnPage, four: "\n\n" + noTextOnPage,
		},
		{name: "empty replies", sourceType: "scanned_pdf", options: `"image_understanding":true`, model: emptyReplies},
		{
			name: "a blank page and a refused one", sourceType: "scanned_pdf", options: `"image_understanding":true`,
			model: saysNoText, two: "\n\n" + noTextOnPage, understanding: "failed",
		},
		{
			name: "switched off", sourceType: "scanned_pdf", options: `"image_understanding":false`, model: model,
			read: "0", total: "2",
		},
		{
			name: "no vision model", sourceType: "scanned_pdf", options: `"vlm_model_id":"","image_understanding":true`,
			model: model, read: "0", total: "2",
		},
		{name: "no scanned page", sourceType: "pdf_text_layer", options: `"image_understanding":true`, model: model},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &temporaryDocumentService{
				fileService: pictureFiles{}, modelService: &fakeVLMModelService{model: &tc.model},
				documentReader: mixedReader{sourceType: tc.sourceType}, imageResolver: docparser.NewImageResolver(),
			}
			content, _, metadata, err := svc.parse(t.Context(), &types.TemporaryDocument{
				FileName: "a (1).pdf", FileType: ".pdf",
				ProcessingOptions: types.JSON(`{"vlm_model_id":"v",` + tc.options + `}`),
			})
			require.NoError(t, err)
			require.Equal(t, mixedPDFText+
				"\n\n![a (1)_page_2.jpg](local://two.jpg)"+tc.two+"\n\nSigned by both sides."+
				"\n\n![a (1)_p3_img1.jpg](local://figure.jpg)"+
				"\n\n![a (1)_page_4.jpg](local://four.jpg)"+tc.four, content)
			// The figure was not read, so the text never stands in for the pictures ("vlm").
			require.Equal(t, tc.understanding, metadata["image_understanding"])
			require.Equal(t, tc.read, metadata["ocr_pages_read"])
			require.Equal(t, tc.total, metadata["ocr_pages_total"])
		})
	}
}

func TestParseReadsAPicture(t *testing.T) {
	model := scriptedVLM{ocr: map[string]string{"picture": "EXIT"}, caption: "a green door sign"}
	svc := &temporaryDocumentService{
		fileService: pictureFiles{}, modelService: &fakeVLMModelService{model: &model},
	}
	content, _, metadata, err := svc.parse(t.Context(), &types.TemporaryDocument{
		FileName: "a.png", FileType: ".png", ProcessingOptions: types.JSON(`{"vlm_model_id":"v"}`),
	})
	require.NoError(t, err)
	require.True(t, strings.HasSuffix(content, "a green door sign\n\nEXIT"), content)
	require.Equal(t, "vlm", metadata["image_understanding"])
}

// stuckVLM answers only when its time is up.
type stuckVLM struct{ scriptedVLM }

func (*stuckVLM) Predict(ctx context.Context, _ [][]byte, _ string) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

func TestParseKeepsTheTextWhenPagesTakeTooLong(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), temporaryDocumentSaveReserve+50*time.Millisecond)
	defer cancel()
	svc := &temporaryDocumentService{
		fileService: pictureFiles{}, modelService: &fakeVLMModelService{model: &stuckVLM{}},
		documentReader: mixedReader{sourceType: "scanned_pdf"},
	}
	content, _, metadata, err := svc.parse(ctx, &types.TemporaryDocument{
		FileName: "a.pdf", FileType: ".pdf",
		ProcessingOptions: types.JSON(`{"vlm_model_id":"v","image_understanding":true}`),
	})
	require.NoError(t, err)
	require.NoError(t, ctx.Err(), "no time left to save the document")
	require.Contains(t, content, mixedPDFText)
	require.Equal(t, "failed", metadata["image_understanding"])
}

func TestPlacePageTextsKeepsTablesWhole(t *testing.T) {
	table := "| ![a](x) | price |\n| --- | --- |"
	pages := []types.ImageRef{{OriginalRef: "x"}, {OriginalRef: "y"}}
	require.Equal(t, table+"\n\n![b](y)\n\nsecond\n\nfirst",
		placePageTexts(table+"\n\n![b](y)", pages, []string{"first", "second"}))
	require.Empty(t, placePageTexts(table, pages, []string{"", ""}))
	require.Equal(t, table+"\n\nsecond", placePageTexts(table, pages, []string{noTextOnPage, "second"}),
		"a blank page that no line shows needs no marker")
}

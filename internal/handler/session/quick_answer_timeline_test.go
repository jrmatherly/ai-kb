package session

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jrmatherly/ai-kb/internal/event"
	"github.com/jrmatherly/ai-kb/internal/stream"
	"github.com/jrmatherly/ai-kb/internal/types"
	"github.com/jrmatherly/ai-kb/internal/types/interfaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func emitTimelineStage(
	t *testing.T,
	bus *event.EventBus,
	toolCallID, toolName string,
	args map[string]any,
	result event.AgentToolResultData,
) {
	t.Helper()
	require.NoError(t, bus.Emit(context.Background(), event.Event{
		Type: event.EventAgentToolCall,
		Data: event.AgentToolCallData{ToolCallID: toolCallID, ToolName: toolName, Arguments: args},
	}))
	result.ToolCallID = toolCallID
	result.ToolName = toolName
	require.NoError(t, bus.Emit(context.Background(), event.Event{
		Type: event.EventAgentToolResult,
		Data: result,
	}))
}

// A turn that searched and cited nothing is exactly the case history replay
// could not reconstruct from knowledge_references, so it must be persisted.
func TestQuickAnswerTimelineRecorderPersistsSearchWithoutResults(t *testing.T) {
	bus := event.NewEventBus()
	msg := &types.Message{}
	registerTimelineRecorder(bus, msg, quickAnswerTimelineTools)

	emitTimelineStage(t, bus, "call-1", "knowledge_search",
		map[string]any{"query": "hello", "search_source": "knowledge"},
		event.AgentToolResultData{
			Output:   "No relevant content found",
			Success:  true,
			Duration: 12,
			Data:     map[string]interface{}{"count": 0, "doc_count": 0, "web_count": 0},
		})

	require.Len(t, msg.AgentSteps, 1)
	require.Len(t, msg.AgentSteps[0].ToolCalls, 1)
	call := msg.AgentSteps[0].ToolCalls[0]
	assert.Equal(t, "knowledge_search", call.Name)
	assert.Equal(t, types.PipelineToolCallIDPrefix+"call-1", call.ID)
	assert.Equal(t, "hello", call.Args["query"])
	require.NotNil(t, call.Result)
	assert.True(t, call.Result.Success)
	assert.Equal(t, "No relevant content found", call.Result.Output)
	assert.Equal(t, 0, call.Result.Data["count"])
	assert.Equal(t, int64(12), call.Duration)
}

func TestQuickAnswerTimelineRecorderKeepsStageOrderAndIgnoresOtherTools(t *testing.T) {
	bus := event.NewEventBus()
	msg := &types.Message{}
	registerTimelineRecorder(bus, msg, quickAnswerTimelineTools)

	emitTimelineStage(t, bus, "call-1", "query_understand", nil,
		event.AgentToolResultData{Output: "Question understood", Success: true})
	emitTimelineStage(t, bus, "call-2", "web_search", nil,
		event.AgentToolResultData{Output: "ignored", Success: true})
	emitTimelineStage(t, bus, "call-3", "knowledge_search", nil,
		event.AgentToolResultData{Output: "Found 3 relevant results", Success: true})
	emitTimelineStage(t, bus, "call-4", "attachment_parsing", nil, event.AgentToolResultData{Success: true})

	require.Len(t, msg.AgentSteps, 1)
	names := make([]string, 0, len(msg.AgentSteps[0].ToolCalls))
	for _, call := range msg.AgentSteps[0].ToolCalls {
		names = append(names, call.Name)
	}
	assert.Equal(t, []string{"query_understand", "knowledge_search", "attachment_parsing"}, names)
}

// A stage that never reported a result belongs to an interrupted turn. Keeping
// it out of history is what stops a reload from showing it as completed.
func TestQuickAnswerTimelineRecorderSkipsStagesWithoutResult(t *testing.T) {
	bus := event.NewEventBus()
	msg := &types.Message{}
	registerTimelineRecorder(bus, msg, quickAnswerTimelineTools)

	require.NoError(t, bus.Emit(context.Background(), event.Event{
		Type: event.EventAgentToolCall,
		Data: event.AgentToolCallData{ToolCallID: "call-1", ToolName: "knowledge_search"},
	}))

	assert.Empty(t, msg.AgentSteps)
}

// Reasoning and timeline stages share one step, so neither may clobber the other.
func TestQuickAnswerReasoningAndTimelineShareOneStep(t *testing.T) {
	bus := event.NewEventBus()
	msg := &types.Message{}
	registerTimelineRecorder(bus, msg, quickAnswerTimelineTools)

	appendQuickAnswerReasoning(msg, "thinking")
	emitTimelineStage(t, bus, "call-1", "knowledge_search", nil,
		event.AgentToolResultData{Output: "No relevant content found", Success: true})
	appendQuickAnswerReasoning(msg, " more")

	require.Len(t, msg.AgentSteps, 1)
	assert.Equal(t, "thinking more", msg.AgentSteps[0].ReasoningContent)
	require.Len(t, msg.AgentSteps[0].ToolCalls, 1)
}

func TestQuickAnswerTruncationPersistsOnSharedStep(t *testing.T) {
	msg := &types.Message{}
	appendQuickAnswerReasoning(msg, "thinking")
	markQuickAnswerTruncated(msg)

	require.Len(t, msg.AgentSteps, 1)
	assert.Equal(t, "thinking", msg.AgentSteps[0].ReasoningContent)
	assert.True(t, msg.AgentSteps[0].Truncated)
}

// Verify the durable completion boundary, including the message update and
// JSON reload, independently of the provider's stream generation.
func TestQuickAnswerFallbackTruncationSurvivesCompletion(t *testing.T) {
	for _, content := range []string{"output budget exhausted", "partial answer"} {
		t.Run(content, func(t *testing.T) {
			messages := &imageCompletionMessages{}
			stream := &imageCompletionStream{}
			h := &Handler{messageService: messages, streamManager: stream}
			bus := event.NewEventBus()
			msg := &types.Message{ID: "m", SessionID: "s", Role: "assistant", Content: content, IsFallback: true}
			appendQuickAnswerReasoning(msg, "reasoning")
			markQuickAnswerTruncated(msg)
			ctx := types.WithExecutionTenant(context.Background(), 1)
			handler := h.setupStreamHandler(ctx, "s", "m", "req", 1, time.Now(), msg, bus)
			require.NoError(t, bus.Emit(ctx, event.Event{
				ID: "fallback", Type: event.EventAgentFinalAnswer,
				Data: event.AgentFinalAnswerData{Content: content, Done: true, IsFallback: true, Truncated: true},
			}))
			require.NotEmpty(t, stream.events)
			require.Equal(t, true, stream.events[0].Data["truncated"])
			require.Equal(t, true, stream.events[0].Data["is_fallback"])
			h.completeQuickAnswerTurn(ctx, &sseStreamContext{
				eventBus: bus, streamHandler: handler, assistantMessage: msg,
			}, "", "")
			require.NotNil(t, messages.saved)
			raw, err := json.Marshal(messages.saved)
			require.NoError(t, err)
			var restored types.Message
			require.NoError(t, json.Unmarshal(raw, &restored))
			require.Equal(t, content, restored.Content)
			require.True(t, restored.IsFallback)
			require.True(t, restored.IsCompleted)
			require.Len(t, restored.AgentSteps, 1)
			require.True(t, restored.AgentSteps[0].Truncated)
			require.Equal(t, "reasoning", restored.AgentSteps[0].ReasoningContent)
		})
	}
}

// The engine reports only its own steps, so a failed picture would vanish from
// an agent turn on reload.
func TestAgentTurnKeepsPreRunSteps(t *testing.T) {
	bus := event.NewEventBus()
	msg := &types.Message{ID: "m"}
	h := NewAgentStreamHandler(context.Background(), "s", "m", "req", 1, time.Time{}, msg,
		stream.NewMemoryStreamManager(), bus, nil, nil, nil)
	h.Subscribe()
	registerTimelineRecorder(bus, msg, agentPreRunTools)

	emitTimelineStage(t, bus, "picture", "image_analysis", nil, event.AgentToolResultData{Error: "unread"})
	emitTimelineStage(t, bus, "search", "knowledge_search", nil, event.AgentToolResultData{Success: true})
	require.Len(t, msg.AgentSteps, 1, "stored even when the engine never starts")
	require.NoError(t, bus.Emit(context.Background(), event.Event{
		Type: event.EventAgentComplete,
		Data: event.AgentCompleteData{MessageID: "m", AgentSteps: []types.AgentStep{{Thought: "engine step"}}},
	}))

	require.Len(t, msg.AgentSteps, 2)
	require.Len(t, msg.AgentSteps[0].ToolCalls, 1, "the engine reports its own searches")
	call := msg.AgentSteps[0].ToolCalls[0]
	assert.Equal(t, "image_analysis", call.Name)
	assert.True(t, types.IsPipelineToolCallID(call.ID), "the model must not get this call replayed")
	assert.False(t, call.Result.Success)
	assert.Equal(t, "engine step", msg.AgentSteps[1].Thought)
}

type readyPicture struct {
	interfaces.TemporaryDocumentService
}

func (readyPicture) Get(context.Context, uint64, string, string) (*types.TemporaryDocument, error) {
	return &types.TemporaryDocument{Status: types.TemporaryDocumentStatusReady}, nil
}

func (readyPicture) ResolveForPrompt(
	context.Context, uint64, string, []string, string,
) (*types.TemporaryDocumentPromptResult, error) {
	return &types.TemporaryDocumentPromptResult{
		Attachments: types.MessageAttachments{{ImagesUnread: true, ImagesSent: 1, ImagesAttached: true}},
		ImageURLs:   []string{"local://a.png"},
	}, nil
}

func TestPicturesCountAsAttachedOnlyWhenTheAgentTakesImages(t *testing.T) {
	for _, upload := range []bool{true, false} {
		reqCtx := newAttachmentReqCtx()
		reqCtx.userMessageID = ""
		reqCtx.attachmentIDs = []string{"a"}
		reqCtx.assistantMessage = &types.Message{}
		reqCtx.images = []ImageAttachment{{Data: "data:inline", URL: "local://inline.png"}}
		reqCtx.customAgent = &types.CustomAgent{Config: types.CustomAgentConfig{ImageUploadEnabled: upload}}
		h := &Handler{temporaryDocuments: readyPicture{}}
		h.resolveTemporaryAttachments(&sseStreamContext{eventBus: event.NewEventBus(), asyncCtx: t.Context()}, reqCtx)
		require.Equal(t, upload, reqCtx.attachments[0].ImagesAttached)
		require.Equal(t, upload, reqCtx.attachments[0].ImagesSent == 1)
		require.Equal(t, upload, len(reqCtx.images) == 2)
		require.Equal(t, "data:inline", reqCtx.buildQARequest().ImageURLs[0],
			"LooseImages expects it first, and describeImages as data")
	}
}

type preRunSession struct{ interfaces.SessionService }

func (preRunSession) UpdateSessionLastRequestState(context.Context, string, *types.SessionLastRequestState) error {
	return nil
}

func (preRunSession) AgentQA(ctx context.Context, _ *types.QARequest, bus *event.EventBus) error {
	for _, tool := range []string{"image_analysis", "knowledge_search"} {
		for _, evt := range []event.Event{
			{Type: event.EventAgentToolCall, Data: event.AgentToolCallData{ToolCallID: tool, ToolName: tool}},
			{Type: event.EventAgentToolResult, Data: event.AgentToolResultData{ToolCallID: tool, ToolName: tool}},
		} {
			if err := bus.Emit(ctx, evt); err != nil {
				return err
			}
		}
	}
	return nil
}

func TestAgentTurnRecordsPreRunSteps(t *testing.T) {
	reqCtx := newAttachmentReqCtx()
	reqCtx.ctx, reqCtx.skipSSE = t.Context(), true
	reqCtx.assistantMessage = &types.Message{ID: "m", SessionID: "sess-1"}
	reqCtx.customAgent = &types.CustomAgent{}
	h := &Handler{
		sessionService: preRunSession{}, messageService: &attachmentMsgStub{},
		streamManager: stream.NewMemoryStreamManager(),
	}
	h.executeQA(reqCtx, qaModeAgent, false)
	require.Len(t, reqCtx.assistantMessage.AgentSteps, 1)
	require.Len(t, reqCtx.assistantMessage.AgentSteps[0].ToolCalls, 1)
	require.Equal(t, "image_analysis", reqCtx.assistantMessage.AgentSteps[0].ToolCalls[0].Name)
}

type resolvedAttachments struct {
	readyPicture
	pending     *bool // the first Get still finds the file being parsed
	attachments types.MessageAttachments
}

func (r resolvedAttachments) Get(context.Context, uint64, string, string) (*types.TemporaryDocument, error) {
	status := types.TemporaryDocumentStatusReady
	if *r.pending {
		*r.pending, status = false, types.TemporaryDocumentStatusProcessing
	}
	return &types.TemporaryDocument{Status: status}, nil
}

func (r resolvedAttachments) ResolveForPrompt(
	context.Context, uint64, string, []string, string,
) (*types.TemporaryDocumentPromptResult, error) {
	return &types.TemporaryDocumentPromptResult{Attachments: r.attachments}, nil
}

func TestUnreadScannedPagesShowOnTheAttachmentStep(t *testing.T) {
	for _, tc := range []struct {
		name        string
		attachments types.MessageAttachments
		pending     bool
		step        bool
		data        []any // ocr_pages_read, ocr_pages_total, ocr_off_pages
	}{
		{"every page read", types.MessageAttachments{{}}, false, false, nil},
		{"pages left unread", types.MessageAttachments{
			{OCRPagesRead: 6, OCRPagesTotal: 15}, {}, {OCRPagesRead: 2, OCRPagesTotal: 5}, {},
		}, false, true, []any{8, 20, nil}},
		{
			"still parsing when asked",
			types.MessageAttachments{{OCRPagesRead: 8, OCRPagesTotal: 20}},
			true, true,
			[]any{8, 20, nil},
		},
		{"scanned OCR off", types.MessageAttachments{{OCRPagesTotal: 3}}, false, true, []any{nil, nil, 3}},
		{"one file each", types.MessageAttachments{
			{OCRPagesTotal: 3}, {OCRPagesRead: 8, OCRPagesTotal: 20},
		}, false, true, []any{8, 20, 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reqCtx := newAttachmentReqCtx()
			reqCtx.userMessageID = ""
			reqCtx.attachmentIDs = []string{"a"}
			msg := &types.Message{}
			bus := event.NewEventBus()
			registerTimelineRecorder(bus, msg, agentPreRunTools)
			started := 0
			bus.On(event.EventAgentToolCall, func(context.Context, event.Event) error { started++; return nil })
			h := &Handler{temporaryDocuments: resolvedAttachments{attachments: tc.attachments, pending: &tc.pending}}
			h.resolveTemporaryAttachments(&sseStreamContext{eventBus: bus, asyncCtx: t.Context()}, reqCtx)
			if !tc.step {
				require.Empty(t, msg.AgentSteps)
				return
			}
			require.Equal(t, 1, started)
			require.Len(t, msg.AgentSteps[0].ToolCalls, 1)
			result := msg.AgentSteps[0].ToolCalls[0].Result
			require.True(t, result.Success)
			require.Equal(t, tc.data, []any{
				result.Data["ocr_pages_read"], result.Data["ocr_pages_total"], result.Data["ocr_off_pages"],
			})
		})
	}
}

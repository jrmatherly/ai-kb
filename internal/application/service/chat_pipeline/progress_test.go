package chatpipeline

import (
	"context"
	"testing"
	"time"

	"github.com/jrmatherly/ai-kb/internal/event"
	"github.com/jrmatherly/ai-kb/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type recordingEventBus struct {
	events []types.Event
}

func (b *recordingEventBus) On(types.EventType, types.EventHandler) {}

func (b *recordingEventBus) Emit(_ context.Context, evt types.Event) error {
	b.events = append(b.events, evt)
	return nil
}

func TestIsConsolidatedRetrievalStage(t *testing.T) {
	cm := &types.ChatManage{}
	assert.True(t, IsConsolidatedRetrievalStage(types.CHUNK_SEARCH_PARALLEL, cm))
	assert.False(t, IsConsolidatedRetrievalStage(types.QUERY_UNDERSTAND, cm))
	assert.False(t, IsConsolidatedRetrievalStage(types.LOAD_HISTORY, cm))
}

func TestLastConsolidatedRetrievalStage(t *testing.T) {
	cm := &types.ChatManage{}
	pipeline := []types.EventType{
		types.LOAD_HISTORY,
		types.QUERY_UNDERSTAND,
		types.CHUNK_SEARCH_PARALLEL,
		types.CHUNK_RERANK,
		types.CHUNK_MERGE,
		types.FILTER_TOP_K,
		types.INTO_CHAT_MESSAGE,
		types.CHAT_COMPLETION_STREAM,
	}
	assert.Equal(t, types.FILTER_TOP_K, LastConsolidatedRetrievalStage(pipeline, cm))
}

func TestShouldCloseRetrievalProgress(t *testing.T) {
	last := types.FILTER_TOP_K

	// Normal completion: only the last retrieval stage closes the window.
	assert.True(t, ShouldCloseRetrievalProgress(types.FILTER_TOP_K, last, nil))
	assert.False(t, ShouldCloseRetrievalProgress(types.CHUNK_SEARCH_PARALLEL, last, nil))

	// ErrSearchNothing at an earlier retrieval stage must still close the
	// window so the frontend stops spinning before the fallback answer streams.
	assert.True(t, ShouldCloseRetrievalProgress(types.CHUNK_SEARCH_PARALLEL, last, ErrSearchNothing))

	// A hard error at any retrieval stage must also close the window.
	assert.True(t, ShouldCloseRetrievalProgress(types.CHUNK_RERANK, last, &PluginError{}))
}

func TestShouldEmitQueryUnderstandProgress(t *testing.T) {
	cm := &types.ChatManage{PipelineRequest: types.PipelineRequest{EnableRewrite: true}}
	assert.True(t, ShouldEmitQueryUnderstandProgress(cm))

	cm.EnableRewrite = false
	assert.False(t, ShouldEmitQueryUnderstandProgress(cm))

	cm.Images = []string{"data:image/png;base64,abc"}
	assert.True(t, ShouldEmitQueryUnderstandProgress(cm))
}

func TestQueryUnderstandProgressEmitsToolCallAndResult(t *testing.T) {
	bus := &recordingEventBus{}
	cm := &types.ChatManage{
		PipelineRequest: types.PipelineRequest{SessionID: "sess-1", EnableRewrite: true},
		PipelineContext: types.PipelineContext{EventBus: bus},
	}

	start := time.Now()
	progress := BeginQueryUnderstandProgress(context.Background(), cm)
	require.NotNil(t, progress)
	EndQueryUnderstandProgress(context.Background(), cm, progress, start, nil)

	require.Len(t, bus.events, 2)
	callData, ok := bus.events[0].Data.(event.AgentToolCallData)
	require.True(t, ok)
	assert.Equal(t, "query_understand", callData.ToolName)
}

func TestRetrievalProgressEmitsSingleToolCallAndResult(t *testing.T) {
	bus := &recordingEventBus{}
	cm := &types.ChatManage{
		PipelineRequest: types.PipelineRequest{SessionID: "sess-1"},
		PipelineContext: types.PipelineContext{EventBus: bus},
		PipelineState: types.PipelineState{
			MergeResult: []*types.SearchResult{{ID: "r1"}, {ID: "r2"}, {ID: "r3"}},
		},
	}

	start := time.Now()
	progress := BeginRetrievalProgress(context.Background(), cm)
	require.NotNil(t, progress)
	EndRetrievalProgress(context.Background(), cm, progress, start, nil)

	require.Len(t, bus.events, 2)
	assert.Equal(t, types.EventType(event.EventAgentToolCall), bus.events[0].Type)
	assert.Equal(t, types.EventType(event.EventAgentToolResult), bus.events[1].Type)

	callData, ok := bus.events[0].Data.(event.AgentToolCallData)
	require.True(t, ok)
	assert.Equal(t, "knowledge_search", callData.ToolName)
	assert.Equal(t, retrievalSourceKnowledge, callData.Arguments["search_source"])

	resultData, ok := bus.events[1].Data.(event.AgentToolResultData)
	require.True(t, ok)
	assert.True(t, resultData.Success)
	assert.Equal(t, 3, resultData.Data["count"])
	assert.Equal(t, 3, resultData.Data["doc_count"])
	assert.Equal(t, 0, resultData.Data["web_count"])
	assert.Equal(t, retrievalSourceKnowledge, resultData.Data["search_source"])
}

// A turn whose candidates all fell below the relevance threshold answers from
// the fallback, which never sees a retrieved chunk. Reporting the raw hits as
// the result count claimed context the answer did not have - and offered a row
// with no references behind it.
func TestRetrievalProgressReportsNoResultsWhenPipelineFellBack(t *testing.T) {
	bus := &recordingEventBus{}
	cm := &types.ChatManage{
		PipelineRequest: types.PipelineRequest{SessionID: "sess-fallback"},
		PipelineContext: types.PipelineContext{EventBus: bus},
		PipelineState: types.PipelineState{
			SearchResult: []*types.SearchResult{{ID: "r1"}, {ID: "r2"}, {ID: "r3"}},
		},
	}

	progress := BeginRetrievalProgress(context.Background(), cm)
	require.NotNil(t, progress)
	EndRetrievalProgress(context.Background(), cm, progress, time.Now(), ErrSearchNothing)

	resultData, ok := bus.events[1].Data.(event.AgentToolResultData)
	require.True(t, ok)
	assert.True(t, resultData.Success)
	assert.Equal(t, 0, resultData.Data["count"])
	assert.Equal(t, 0, resultData.Data["doc_count"])
	assert.Equal(t, 0, resultData.Data["web_count"])
	assert.Equal(t, 3, resultData.Data["candidate_count"])
	assert.Equal(t, "Matched 3 candidate(s), none relevant enough to use", resultData.Output)
}

func TestRetrievalProgressReportsNothingFoundWhenThereWereNoCandidates(t *testing.T) {
	bus := &recordingEventBus{}
	cm := &types.ChatManage{
		PipelineRequest: types.PipelineRequest{SessionID: "sess-empty"},
		PipelineContext: types.PipelineContext{EventBus: bus},
	}

	progress := BeginRetrievalProgress(context.Background(), cm)
	require.NotNil(t, progress)
	EndRetrievalProgress(context.Background(), cm, progress, time.Now(), ErrSearchNothing)

	resultData, ok := bus.events[1].Data.(event.AgentToolResultData)
	require.True(t, ok)
	assert.Equal(t, 0, resultData.Data["count"])
	assert.Equal(t, 0, resultData.Data["candidate_count"])
	assert.Equal(t, "No relevant content found", resultData.Output)
}

func TestRetrievalProgressWebOnlySearchSource(t *testing.T) {
	bus := &recordingEventBus{}
	cm := &types.ChatManage{
		PipelineRequest: types.PipelineRequest{
			SessionID:        "sess-web",
			WebSearchEnabled: true,
		},
		PipelineContext: types.PipelineContext{EventBus: bus},
		PipelineState: types.PipelineState{
			MergeResult: []*types.SearchResult{
				{ID: "w1", ChunkType: "web_search"},
				{ID: "w2", KnowledgeSource: "web_search"},
			},
		},
	}

	start := time.Now()
	progress := BeginRetrievalProgress(context.Background(), cm)
	require.NotNil(t, progress)
	EndRetrievalProgress(context.Background(), cm, progress, start, nil)

	callData, ok := bus.events[0].Data.(event.AgentToolCallData)
	require.True(t, ok)
	assert.Equal(t, retrievalSourceWeb, callData.Arguments["search_source"])

	resultData, ok := bus.events[1].Data.(event.AgentToolResultData)
	require.True(t, ok)
	assert.Equal(t, 2, resultData.Data["count"])
	assert.Equal(t, 0, resultData.Data["doc_count"])
	assert.Equal(t, 2, resultData.Data["web_count"])
	assert.Equal(t, retrievalSourceWeb, resultData.Data["search_source"])
}

func TestReportUnreadImages(t *testing.T) {
	read := types.MessageAttachment{}
	unread := types.MessageAttachment{ImagesUnread: true}
	sentAlong := types.MessageAttachment{ImagesUnread: true, ImagesAttached: true}
	for _, tc := range []struct {
		name        string
		attachments types.MessageAttachments
		imagesRead  bool
		reported    string
	}{
		{"nothing failed", types.MessageAttachments{read}, false, ""},
		{"text-only model", types.MessageAttachments{read, sentAlong, unread}, false, "2 attachment(s)"},
		{"model reads the pictures itself", types.MessageAttachments{sentAlong}, true, ""},
		{"picture was not sent along", types.MessageAttachments{unread}, true, "1 attachment(s)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bus := &recordingEventBus{}
			ReportUnreadImages(t.Context(), bus, "s1", tc.attachments, tc.imagesRead)
			if tc.reported == "" {
				require.Empty(t, bus.events)
				return
			}
			require.Len(t, bus.events, 2)
			call := bus.events[0].Data.(event.AgentToolCallData)
			result := bus.events[1].Data.(event.AgentToolResultData)
			require.Equal(t, "image_analysis", call.ToolName)
			require.Equal(t, call.ToolCallID, result.ToolCallID)
			require.Equal(t, "image_analysis", result.ToolName)
			require.False(t, result.Success)
			require.Contains(t, result.Error, tc.reported)
		})
	}
}

func TestWatchRefusedImages(t *testing.T) {
	sent := func(att types.MessageAttachment) types.MessageAttachments {
		att.ImagesSent = 1
		return types.MessageAttachments{att}
	}
	one := []string{"local://a.png"}
	for _, tc := range []struct {
		name        string
		images      []string
		attachments types.MessageAttachments
		reported    bool
	}{
		{"inline picture", one, nil, true},
		{"attachment nobody read", one, sent(types.MessageAttachment{ImagesAttached: true}), true},
		{
			"attachment that failed at upload", one,
			sent(types.MessageAttachment{ImagesUnread: true, ImagesAttached: true}), true,
		},
		{"already reported", one, sent(types.MessageAttachment{ImagesUnread: true}), false},
		{"text covers the picture", one, sent(types.MessageAttachment{ImagesRead: true, ImagesAttached: true}), false},
		{
			"covered attachment and an inline picture",
			[]string{"local://a.png", "data:"},
			sent(types.MessageAttachment{ImagesRead: true, ImagesAttached: true}), true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bus := &recordingEventBus{}
			ctx := WatchRefusedImages(t.Context(), bus, "s1", tc.images, tc.attachments)
			require.Empty(t, bus.events, "nothing was refused yet")
			types.NotifyImagesRefused(ctx)
			types.NotifyImagesRefused(ctx) // an agent asks the model once per round
			if !tc.reported {
				require.Empty(t, bus.events)
				return
			}
			require.Len(t, bus.events, 2)
			require.False(t, bus.events[1].Data.(event.AgentToolResultData).Success)
		})
	}
}

func TestReportUnreadLooseImages(t *testing.T) {
	for _, tc := range []struct {
		name     string
		change   func(*types.ChatManage)
		reported bool
	}{
		{"nobody described it", func(*types.ChatManage) {}, true},
		{"described", func(cm *types.ChatManage) { cm.ImageDescription = "a red square" }, false},
		{"chat model reads it", func(cm *types.ChatManage) { cm.ChatModelSupportsVision = true }, false},
		{"no vision model", func(cm *types.ChatManage) { cm.VLMModelID = "" }, false},
		{"picture of an attachment", func(cm *types.ChatManage) {
			cm.Attachments = types.MessageAttachments{{ImagesSent: 1}}
		}, false},
		{"attachment already reported", func(cm *types.ChatManage) {
			cm.Attachments = types.MessageAttachments{{ImagesUnread: true}}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bus := &recordingEventBus{}
			cm := &types.ChatManage{
				PipelineRequest: types.PipelineRequest{Images: []string{"data:"}, VLMModelID: "vision"},
				PipelineContext: types.PipelineContext{EventBus: bus},
			}
			tc.change(cm)
			ReportUnreadLooseImages(t.Context(), cm)
			require.Equal(t, tc.reported, len(bus.events) == 2)
		})
	}
}

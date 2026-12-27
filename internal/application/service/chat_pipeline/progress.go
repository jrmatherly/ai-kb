package chatpipeline

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jrmatherly/ai-kb/internal/event"
	"github.com/jrmatherly/ai-kb/internal/types"
)

const (
	retrievalProgressTool       = "knowledge_search"
	queryUnderstandProgressTool = "query_understand"
	imageAnalysisTool           = "image_analysis"

	retrievalSourceKnowledge = "knowledge"
	retrievalSourceWeb       = "web"
	retrievalSourceMixed     = "mixed"
)

// StageProgress tracks an in-flight pipeline progress tool_call.
type StageProgress struct {
	toolCallID string
	toolName   string
}

// ShouldEmitQueryUnderstandProgress reports whether the query-understand stage
// will actually run (rewrite enabled or images attached).
func ShouldEmitQueryUnderstandProgress(chatManage *types.ChatManage) bool {
	if chatManage == nil {
		return false
	}
	return chatManage.EnableRewrite || len(chatManage.Images) > 0
}

// IsConsolidatedRetrievalStage reports whether a pipeline stage belongs to the
// single user-visible "knowledge search" progress window (search → rerank → merge).
func IsConsolidatedRetrievalStage(stage types.EventType, chatManage *types.ChatManage) bool {
	if chatManage == nil {
		return false
	}
	switch stage {
	case types.CHUNK_SEARCH_PARALLEL, types.CHUNK_RERANK, types.CHUNK_MERGE, types.FILTER_TOP_K:
		return chatManage.NeedsRetrieval()
	case types.WEB_FETCH:
		return chatManage.WebSearchEnabled
	case types.DATA_ANALYSIS:
		return chatManage.DataAnalysisEnabled && chatManage.NeedsRetrieval()
	default:
		return false
	}
}

// LastConsolidatedRetrievalStage returns the last retrieval-related stage in the
// assembled pipeline, or empty when none apply.
func LastConsolidatedRetrievalStage(eventList []types.EventType, chatManage *types.ChatManage) types.EventType {
	var last types.EventType
	for _, stage := range eventList {
		if IsConsolidatedRetrievalStage(stage, chatManage) {
			last = stage
		}
	}
	return last
}

// ShouldCloseRetrievalProgress reports whether the consolidated retrieval
// progress window must be closed after a pipeline stage. It returns true when
// either the planned last retrieval stage completed, or a retrieval stage
// short-circuited the pipeline with an error - including ErrSearchNothing,
// which routes into the fallback response. Closing on the error paths prevents
// the frontend "knowledge_search" spinner from hanging forever when the
// pipeline early-returns before reaching the last retrieval stage.
func ShouldCloseRetrievalProgress(stage, lastRetrievalStage types.EventType, stageErr *PluginError) bool {
	return stage == lastRetrievalStage || stageErr != nil
}

// BeginRetrievalProgress emits a single pending knowledge_search tool_call.
func BeginRetrievalProgress(ctx context.Context, chatManage *types.ChatManage) *StageProgress {
	if chatManage == nil || chatManage.EventBus == nil {
		return nil
	}

	toolCallID := uuid.New().String()
	args := map[string]any{
		"search_source": retrievalSearchSource(chatManage),
	}
	if chatManage.RewriteQuery != "" {
		args["query"] = chatManage.RewriteQuery
	} else if chatManage.Query != "" {
		args["query"] = chatManage.Query
	}

	_ = chatManage.EventBus.Emit(ctx, types.Event{
		Type:      types.EventType(event.EventAgentToolCall),
		SessionID: chatManage.SessionID,
		Data: event.AgentToolCallData{
			ToolCallID: toolCallID,
			ToolName:   retrievalProgressTool,
			Arguments:  args,
		},
	})

	return &StageProgress{toolCallID: toolCallID, toolName: retrievalProgressTool}
}

// BeginQueryUnderstandProgress emits a pending query_understand tool_call.
func BeginQueryUnderstandProgress(ctx context.Context, chatManage *types.ChatManage) *StageProgress {
	if chatManage == nil || chatManage.EventBus == nil || !ShouldEmitQueryUnderstandProgress(chatManage) {
		return nil
	}

	toolCallID := uuid.New().String()
	args := map[string]any{}
	if chatManage.Query != "" {
		args["query"] = chatManage.Query
	}
	if len(chatManage.Images) > 0 {
		args["has_images"] = true
	}

	_ = chatManage.EventBus.Emit(ctx, types.Event{
		Type:      types.EventType(event.EventAgentToolCall),
		SessionID: chatManage.SessionID,
		Data: event.AgentToolCallData{
			ToolCallID: toolCallID,
			ToolName:   queryUnderstandProgressTool,
			Arguments:  args,
		},
	})

	return &StageProgress{toolCallID: toolCallID, toolName: queryUnderstandProgressTool}
}

// EndQueryUnderstandProgress emits the matching tool_result for query understanding.
func EndQueryUnderstandProgress(
	ctx context.Context,
	chatManage *types.ChatManage,
	progress *StageProgress,
	start time.Time,
	stageErr *PluginError,
) {
	if progress == nil || chatManage == nil || chatManage.EventBus == nil {
		return
	}

	success := stageErr == nil
	output := ""
	if success {
		output = "Query understood"
	}

	var errMsg string
	if !success && stageErr != nil && stageErr.Err != nil {
		errMsg = stageErr.Err.Error()
	}

	_ = chatManage.EventBus.Emit(ctx, types.Event{
		Type:      types.EventType(event.EventAgentToolResult),
		SessionID: chatManage.SessionID,
		Data: event.AgentToolResultData{
			ToolCallID: progress.toolCallID,
			ToolName:   queryUnderstandProgressTool,
			Output:     output,
			Error:      errMsg,
			Success:    success,
			Duration:   time.Since(start).Milliseconds(),
		},
	})
}

// EndRetrievalProgress emits the matching tool_result for the consolidated retrieval window.
func EndRetrievalProgress(
	ctx context.Context,
	chatManage *types.ChatManage,
	progress *StageProgress,
	start time.Time,
	stageErr *PluginError,
) {
	if progress == nil || chatManage == nil || chatManage.EventBus == nil {
		return
	}

	count, docCount, webCount := retrievalResultBreakdown(chatManage)

	// ErrSearchNothing means retrieval short-circuited the pipeline into the
	// fallback answer: nothing survived filtering, and the fallback prompt gets
	// a knowledge-base listing rather than any retrieved chunk. So no chunk
	// reached the model, and none can be cited either. Reporting the raw hits as
	// the result count is what made the timeline promise results the answer never
	// saw - and offer a row with no references to open. The raw hits stay
	// available as candidates, which is the useful part when a threshold is what
	// rejected them.
	candidateCount := 0
	if stageErr == ErrSearchNothing {
		candidateCount = count
		count, docCount, webCount = 0, 0, 0
	}

	searchSource := retrievalSearchSource(chatManage)
	if count > 0 {
		switch {
		case docCount > 0 && webCount > 0:
			searchSource = retrievalSourceMixed
		case webCount > 0:
			searchSource = retrievalSourceWeb
		default:
			searchSource = retrievalSourceKnowledge
		}
	}
	success := stageErr == nil || stageErr == ErrSearchNothing
	output := ""
	if success {
		switch {
		case count > 0:
			output = fmt.Sprintf("Found %d relevant result(s)", count)
		case candidateCount > 0:
			output = fmt.Sprintf("Matched %d candidate(s), none relevant enough to use", candidateCount)
		default:
			output = "No relevant content found"
		}
	}

	var errMsg string
	if !success && stageErr != nil && stageErr.Err != nil {
		errMsg = stageErr.Err.Error()
	}

	_ = chatManage.EventBus.Emit(ctx, types.Event{
		Type:      types.EventType(event.EventAgentToolResult),
		SessionID: chatManage.SessionID,
		Data: event.AgentToolResultData{
			ToolCallID: progress.toolCallID,
			ToolName:   retrievalProgressTool,
			Output:     output,
			Error:      errMsg,
			Success:    success,
			Duration:   time.Since(start).Milliseconds(),
			Data: map[string]interface{}{
				"count":           count,
				"doc_count":       docCount,
				"web_count":       webCount,
				"search_source":   searchSource,
				"candidate_count": candidateCount,
			},
		},
	})
}

// ReportUnreadImages emits a failed image_analysis step when the vision model
// could not read an attachment's pictures at upload and nothing in this turn
// read them either. imagesRead says that the pictures sent along were read, by
// the chat model itself or by the query understanding stage.
func ReportUnreadImages(
	ctx context.Context, bus types.EventBusInterface, sessionID string,
	attachments types.MessageAttachments, imagesRead bool,
) {
	unread := 0
	for _, att := range attachments {
		if att.ImagesUnread && (!imagesRead || !att.ImagesAttached) {
			unread++
		}
	}
	if unread > 0 {
		emitUnreadImages(ctx, bus, sessionID, fmt.Sprintf(
			"The vision model could not read all pictures in %d attachment(s), "+
				"so the answer may miss their content", unread))
	}
}

// ReportUnreadLooseImages emits a failed image_analysis step when the vision
// model of a text-only chat model described none of the pictures that were sent
// without an attachment. The query understanding stage is the only one that
// reads those on the retrieval path. A turn whose attachments ReportUnreadImages
// has reported needs no second step.
func ReportUnreadLooseImages(ctx context.Context, cm *types.ChatManage) {
	if cm.ChatModelSupportsVision || cm.VLMModelID == "" || cm.ImageDescription != "" ||
		len(LooseImages(cm.Images, cm.Attachments)) == 0 ||
		slices.ContainsFunc(cm.Attachments, func(att types.MessageAttachment) bool { return att.ImagesUnread }) {
		return
	}
	emitUnreadImages(ctx, cm.EventBus, cm.SessionID,
		"The vision model could not read the pictures, so the answer may miss their content")
}

// WatchRefusedImages returns a context that emits a failed image_analysis step,
// once, when the chat model refuses the turn's pictures and answers without
// them, unless the attachments' text covers every picture.
func WatchRefusedImages(
	ctx context.Context, bus types.EventBusInterface, sessionID string,
	images []string, attachments types.MessageAttachments,
) context.Context {
	missed := len(LooseImages(images, attachments)) > 0
	for _, att := range attachments {
		// ReportUnreadImages has reported one that was not sent completely.
		reported := att.ImagesUnread && !att.ImagesAttached
		missed = missed || (att.ImagesSent > 0 && !att.ImagesRead && !reported)
	}
	if !missed {
		return ctx
	}
	var once sync.Once
	return types.WithImagesRefusedHook(ctx, func() {
		once.Do(func() {
			emitUnreadImages(ctx, bus, sessionID,
				"The chat model did not take the pictures, so the answer may miss their content")
		})
	})
}

// LooseImages returns the pictures that belong to no attachment: those sent
// inline, or from an IM channel without text that covers them. The callers put
// them before the pictures of attachments.
func LooseImages(images []string, attachments types.MessageAttachments) []string {
	loose := len(images)
	for _, att := range attachments {
		loose -= att.ImagesSent
	}
	return images[:max(loose, 0)]
}

func emitUnreadImages(ctx context.Context, bus types.EventBusInterface, sessionID, reason string) {
	RunImageAnalysisStep(ctx, bus, sessionID, func() error { return errors.New(reason) })
}

// RunImageAnalysisStep shows an image_analysis step while analyze runs, or only
// runs it when bus is nil. The step fails with the error of analyze. A stopped
// turn gets no result, so that the step does not come back from a reload as
// failed.
func RunImageAnalysisStep(ctx context.Context, bus types.EventBusInterface, sessionID string, analyze func() error) {
	if bus == nil {
		_ = analyze()
		return
	}
	toolCallID := uuid.New().String()
	_ = bus.Emit(ctx, types.Event{
		Type:      types.EventType(event.EventAgentToolCall),
		SessionID: sessionID,
		Data:      event.AgentToolCallData{ToolCallID: toolCallID, ToolName: imageAnalysisTool},
	})
	start := time.Now()
	result := event.AgentToolResultData{ToolCallID: toolCallID, ToolName: imageAnalysisTool}
	err := analyze()
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		result.Error = err.Error()
	} else {
		result.Success, result.Output = true, "Image content viewed"
	}
	result.Duration = time.Since(start).Milliseconds()
	_ = bus.Emit(ctx, types.Event{
		Type:      types.EventType(event.EventAgentToolResult),
		SessionID: sessionID,
		Data:      result,
	})
}

func hasKBRetrievalTargets(chatManage *types.ChatManage) bool {
	if chatManage == nil {
		return false
	}
	return types.HasKnowledgeRetrievalScope(
		chatManage.SearchTargets,
		chatManage.KnowledgeBaseIDs,
		chatManage.KnowledgeIDs,
	)
}

func retrievalSearchSource(chatManage *types.ChatManage) string {
	hasKB := hasKBRetrievalTargets(chatManage)
	hasWeb := chatManage != nil && chatManage.WebSearchEnabled
	switch {
	case hasKB && hasWeb:
		return retrievalSourceMixed
	case hasWeb:
		return retrievalSourceWeb
	default:
		return retrievalSourceKnowledge
	}
}

func retrievalResults(chatManage *types.ChatManage) []*types.SearchResult {
	switch {
	case len(chatManage.MergeResult) > 0:
		return chatManage.MergeResult
	case len(chatManage.RerankResult) > 0:
		return chatManage.RerankResult
	default:
		return chatManage.SearchResult
	}
}

func retrievalResultBreakdown(chatManage *types.ChatManage) (total, docCount, webCount int) {
	for _, result := range retrievalResults(chatManage) {
		if result == nil {
			continue
		}
		total++
		if isWebSearchResult(result) {
			webCount++
		} else {
			docCount++
		}
	}
	return total, docCount, webCount
}

func isWebSearchResult(result *types.SearchResult) bool {
	if strings.EqualFold(result.ChunkType, "web_search") {
		return true
	}
	return strings.EqualFold(result.KnowledgeSource, "web_search")
}

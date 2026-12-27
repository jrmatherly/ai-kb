package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jrmatherly/ai-kb/internal/agent/tools"
	chatpipeline "github.com/jrmatherly/ai-kb/internal/application/service/chat_pipeline"
	"github.com/jrmatherly/ai-kb/internal/config"
	"github.com/jrmatherly/ai-kb/internal/event"
	"github.com/jrmatherly/ai-kb/internal/models/chat"
	"github.com/jrmatherly/ai-kb/internal/models/rerank"
	"github.com/jrmatherly/ai-kb/internal/models/vlm"
	"github.com/jrmatherly/ai-kb/internal/types"
	"github.com/jrmatherly/ai-kb/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

const pictureDataURI = "data:image/png;base64,cGljdHVyZQ==" // "picture"

// describingModels serves a vision model that knows one picture.
type describingModels struct {
	*stubModelService
	loadErr error
	calls   int
}

func (m *describingModels) GetVLMModel(context.Context, string) (vlm.VLM, error) { return m, m.loadErr }
func (m *describingModels) GetModelName() string                                 { return "vision" }
func (m *describingModels) GetModelID() string                                   { return "vision" }
func (m *describingModels) Predict(_ context.Context, images [][]byte, prompt string) (string, error) {
	m.calls++
	switch {
	case !strings.Contains(prompt, "what is this?"):
		return "", errors.New("the question is missing")
	case string(images[0]) == "picture":
		return "a red square", nil
	case string(images[0]) == "blank":
		return " \n", nil
	}
	return "", errors.New("no such picture")
}

type noKnowledgeBases struct {
	interfaces.KnowledgeBaseService
}

func (noKnowledgeBases) ListKnowledgeBases(context.Context) ([]*types.KnowledgeBase, error) {
	return nil, nil
}

// heardPrompt records the text that the chat model of either path receives.
type heardPrompt struct {
	*agentService
	interfaces.AgentEngine
	text string
}

func (h *heardPrompt) ActivationEvents() []types.EventType {
	return []types.EventType{types.CHAT_COMPLETION_STREAM}
}

func (h *heardPrompt) OnEvent(
	_ context.Context, _ types.EventType, cm *types.ChatManage, next func() *chatpipeline.PluginError,
) *chatpipeline.PluginError {
	h.text = cm.UserContent
	return next()
}

func (h *heardPrompt) CreateAgentEngine(
	context.Context, *types.AgentConfig, chat.Chat, rerank.Reranker, *event.EventBus, string, string,
) (interfaces.AgentEngine, error) {
	return h, nil
}

func (h *heardPrompt) Execute(
	_ context.Context, _, _, query string, _ []chat.Message, _ ...[]string,
) (*types.AgentState, error) {
	h.text = query
	return nil, nil
}

// A turn that searches nothing has no query understanding stage, so the service
// itself must have the pictures described, whoever calls it.
func TestTurnDescribesPicturesForATextOnlyChatModel(t *testing.T) {
	const described = "[User-uploaded image content]\na red square"
	for _, tc := range []struct {
		name        string
		vision      bool
		noVLM       bool
		loadErr     error
		images      []string
		attachments types.MessageAttachments
		calls       int
		steps       []bool // success of each step shown
		described   bool
	}{
		{name: "inline picture", images: []string{pictureDataURI}, calls: 1, steps: []bool{true}, described: true},
		{
			name: "IM picture without text", images: []string{pictureDataURI},
			attachments: types.MessageAttachments{{FileName: "a.png"}}, calls: 1, steps: []bool{true}, described: true,
		},
		{
			name: "IM picture with text", images: []string{pictureDataURI},
			attachments: types.MessageAttachments{{ImagesSent: 1, ImagesRead: true}},
			calls:       1, described: true,
		},
		{
			name: "IM picture with text that fails", images: []string{"data:image/png;base64,AAAA"},
			attachments: types.MessageAttachments{{ImagesSent: 1, ImagesRead: true}},
			calls:       1,
		},
		{
			name: "uploaded picture", images: []string{"local://uploaded.png"},
			attachments: types.MessageAttachments{{ImagesSent: 1, ImagesRead: true}},
		},
		{
			name: "inline picture next to an uploaded one", images: []string{pictureDataURI, "local://uploaded.png"},
			attachments: types.MessageAttachments{{ImagesSent: 1, ImagesRead: true}},
			calls:       1, steps: []bool{true}, described: true,
		},
		{
			name: "one of two pictures fails", images: []string{pictureDataURI, "data:image/png;base64,AAAA"},
			calls: 2, steps: []bool{false}, described: true,
		},
		{name: "empty reply", images: []string{"data:image/png;base64,Ymxhbms="}, calls: 1, steps: []bool{false}},
		{
			name: "vision model cannot be loaded", loadErr: errors.New("deleted"),
			images: []string{pictureDataURI}, steps: []bool{false},
		},
		{name: "broken picture", images: []string{"data:image/png;base64,%%"}, steps: []bool{false}},
		{name: "chat model reads it", vision: true, images: []string{pictureDataURI}},
		{name: "no vision model", noVLM: true, images: []string{pictureDataURI}},
		{name: "no picture"},
	} {
		for _, agentMode := range []bool{false, true} {
			t.Run(tc.name+map[bool]string{false: "/quick answer", true: "/agent"}[agentMode], func(t *testing.T) {
				models := &describingModels{loadErr: tc.loadErr, stubModelService: &stubModelService{
					chatModel: &captureChatModel{},
					modelsByID: map[string]*types.Model{"m": {
						ID: "m", Type: types.ModelTypeKnowledgeQA,
						Parameters: types.ModelParameters{SupportsVision: tc.vision},
					}},
				}}
				heard := &heardPrompt{agentService: &agentService{}}
				events := chatpipeline.NewEventManager()
				events.Register(heard)
				svc := &sessionService{
					cfg: &config.Config{Conversation: &config.ConversationConfig{
						Summary: &config.SummaryConfig{},
					}},
					modelService: models, eventManager: events, agentService: heard,
					knowledgeBaseService: noKnowledgeBases{}, webSearchProviderRepo: noProviders{},
				}
				bus := event.NewEventBus()
				var steps []bool
				started := 0
				bus.On(event.EventAgentToolCall, func(context.Context, event.Event) error {
					require.Zero(t, models.calls, "the step shows while the vision model works")
					started++
					return nil
				})
				bus.On(event.EventAgentToolResult, func(_ context.Context, evt event.Event) error {
					data := evt.Data.(event.AgentToolResultData)
					require.Equal(t, "image_analysis", data.ToolName)
					steps = append(steps, data.Success)
					return nil
				})
				agent := &types.CustomAgent{ID: "a", TenantID: 7, Config: types.CustomAgentConfig{
					ModelID: "m", VLMModelID: "vision", AllowedTools: []string{tools.ToolThinking},
					// Neither finds anything to search: there is no knowledge base,
					// and the agent overrules the web search of the request.
					KBSelectionMode: "all", WebSearchEnabled: false,
				}}
				if tc.noVLM {
					agent.Config.VLMModelID = ""
				}
				run := svc.KnowledgeQA
				if agentMode {
					run = svc.AgentQA
				}
				ctx := context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7))
				require.NoError(t, run(ctx, &types.QARequest{
					Session: &types.Session{ID: "s1", TenantID: 7}, Query: "what is this?",
					CustomAgent: agent, WebSearchEnabled: true,
					ImageURLs: tc.images, Attachments: tc.attachments,
				}, bus))
				require.Equal(t, tc.calls, models.calls)
				require.Equal(t, tc.steps, steps)
				require.Len(t, steps, started)
				require.Contains(t, heard.text, "what is this?")
				if tc.described {
					require.Contains(t, heard.text, described)
				} else {
					require.NotContains(t, heard.text, "image content")
				}
			})
		}
	}
}

// stoppedModels serves a vision model during whose first call the user stops the turn.
type stoppedModels struct {
	describingModels
	stop context.CancelFunc
}

func (m *stoppedModels) GetVLMModel(context.Context, string) (vlm.VLM, error) { return m, nil }
func (m *stoppedModels) Predict(ctx context.Context, _ [][]byte, _ string) (string, error) {
	m.calls++
	m.stop()
	return "", ctx.Err()
}

func TestStoppedTurnReportsNoUnreadPicture(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	models := &stoppedModels{stop: stop}
	bus := event.NewEventBus()
	bus.On(event.EventAgentToolResult, func(context.Context, event.Event) error {
		t.Error("a stopped step has no result")
		return nil
	})
	svc := &sessionService{modelService: models}
	require.Empty(t, svc.describeImages(ctx, &types.QARequest{
		Session:     &types.Session{ID: "s1"},
		CustomAgent: &types.CustomAgent{Config: types.CustomAgentConfig{VLMModelID: "vision"}},
		ImageURLs:   []string{pictureDataURI, pictureDataURI},
	}, bus.AsEventBusInterface()))
	require.Equal(t, 1, models.calls, "the second picture is not sent")
}

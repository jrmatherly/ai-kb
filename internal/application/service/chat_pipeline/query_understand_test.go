package chatpipeline

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jrmatherly/ai-kb/internal/config"
	"github.com/jrmatherly/ai-kb/internal/models/api"
	"github.com/jrmatherly/ai-kb/internal/models/chat"
	"github.com/jrmatherly/ai-kb/internal/types"
	"github.com/stretchr/testify/require"
)

func TestApplyIntentPromptOverride_AgentOverrideWins(t *testing.T) {
	cm := &types.ChatManage{
		PipelineRequest: types.PipelineRequest{
			IntentPromptOverrides: map[string]string{"chitchat": "agent prompt"},
		},
		PipelineState: types.PipelineState{Intent: types.IntentChitchat},
	}
	global := map[string]string{"chitchat": "global prompt"}

	if !applyIntentPromptOverride(cm, global) {
		t.Fatal("expected applied=true")
	}
	if cm.SystemPromptOverride != "agent prompt" {
		t.Errorf("override: got %q, want %q", cm.SystemPromptOverride, "agent prompt")
	}
}

func TestApplyIntentPromptOverride_PreservesAgentWhitespace(t *testing.T) {
	// Agent-supplied prompts with surrounding whitespace must reach the model
	// verbatim; trim is only used for emptiness detection.
	raw := "  agent prompt with trailing newline\n"
	cm := &types.ChatManage{
		PipelineRequest: types.PipelineRequest{
			IntentPromptOverrides: map[string]string{"chitchat": raw},
		},
		PipelineState: types.PipelineState{Intent: types.IntentChitchat},
	}

	if !applyIntentPromptOverride(cm, nil) {
		t.Fatal("expected applied=true")
	}
	if cm.SystemPromptOverride != raw {
		t.Errorf("override: got %q, want %q", cm.SystemPromptOverride, raw)
	}
}

func TestApplyIntentPromptOverride_BlankAgentFallsBackToGlobal(t *testing.T) {
	cm := &types.ChatManage{
		PipelineRequest: types.PipelineRequest{
			IntentPromptOverrides: map[string]string{"chitchat": "   \n\t  "},
		},
		PipelineState: types.PipelineState{Intent: types.IntentChitchat},
	}
	global := map[string]string{"chitchat": "global prompt"}

	if !applyIntentPromptOverride(cm, global) {
		t.Fatal("expected applied=true")
	}
	if cm.SystemPromptOverride != "global prompt" {
		t.Errorf("override: got %q, want %q", cm.SystemPromptOverride, "global prompt")
	}
}

func TestApplyIntentPromptOverride_NoOverrideAndNoGlobal(t *testing.T) {
	cm := &types.ChatManage{
		PipelineState: types.PipelineState{Intent: types.IntentChitchat},
	}

	if applyIntentPromptOverride(cm, nil) {
		t.Fatal("expected applied=false")
	}
	if cm.SystemPromptOverride != "" {
		t.Errorf("override should remain empty, got %q", cm.SystemPromptOverride)
	}
}

func TestApplyIntentPromptOverride_GlobalOnly(t *testing.T) {
	cm := &types.ChatManage{
		PipelineState: types.PipelineState{Intent: types.IntentGreeting},
	}
	global := map[string]string{"greeting": "hi there"}

	if !applyIntentPromptOverride(cm, global) {
		t.Fatal("expected applied=true")
	}
	if cm.SystemPromptOverride != "hi there" {
		t.Errorf("override: got %q, want %q", cm.SystemPromptOverride, "hi there")
	}
}

// TestParseOutput_UnparsableFallsBackToOriginalQuery pins the degradation
// contract for query understanding: when the LLM returns output that cannot be
// parsed as the structured {"rewrite_query","intent",...} JSON, RewriteQuery
// must remain the original user query (which OnEvent sets before calling
// parseOutput) instead of leaking the raw model text into the downstream
// retrieval query.
func TestParseOutput_UnparsableFallsBackToOriginalQuery(t *testing.T) {
	p := &PluginQueryUnderstand{}
	cm := &types.ChatManage{
		PipelineState: types.PipelineState{
			RewriteQuery: "original user query",
			Intent:       types.IntentKBSearch,
		},
	}

	p.parseOutput(cm, "The answer is: check the admin console")

	if cm.RewriteQuery != "original user query" {
		t.Fatalf("RewriteQuery = %q, want original user query", cm.RewriteQuery)
	}
	if cm.Intent != types.IntentKBSearch {
		t.Errorf("Intent = %q, want kb_search", cm.Intent)
	}
}

// TestParseOutput_UnparsableBlankDoesNotRewrite verifies that empty LLM output
// also leaves the original query untouched.
func TestParseOutput_UnparsableBlankDoesNotRewrite(t *testing.T) {
	p := &PluginQueryUnderstand{}
	cm := &types.ChatManage{
		PipelineState: types.PipelineState{
			RewriteQuery: "original user query",
			Intent:       types.IntentKBSearch,
		},
	}

	p.parseOutput(cm, "   \n\t  ")

	if cm.RewriteQuery != "original user query" {
		t.Fatalf("RewriteQuery = %q, want original user query", cm.RewriteQuery)
	}
}

// TestParseOutput_ValidJSONStillAppliesRewrite guards the happy path: a
// well-formed structured output still overrides RewriteQuery and Intent.
func TestParseOutput_ValidJSONStillAppliesRewrite(t *testing.T) {
	p := &PluginQueryUnderstand{}
	cm := &types.ChatManage{
		PipelineState: types.PipelineState{
			RewriteQuery: "original user query",
			Intent:       types.IntentKBSearch,
		},
	}

	p.parseOutput(cm, `{"rewrite_query":"rewritten query","intent":"summarize"}`)

	if cm.RewriteQuery != "rewritten query" {
		t.Fatalf("RewriteQuery = %q, want rewritten query", cm.RewriteQuery)
	}
	if cm.Intent != types.IntentSummarize {
		t.Errorf("Intent = %q, want summarize", cm.Intent)
	}
}

// A reply cut off by the token cap still yields the fields written before
// the cut, including the partial image description.
func TestParseOutputSalvagesTruncatedReply(t *testing.T) {
	p := &PluginQueryUnderstand{}
	cm := &types.ChatManage{PipelineRequest: types.PipelineRequest{Query: ""}}
	p.parseOutput(cm, `{"rewrite_query":"How do I fix error ERR_4012","intent":"kb_search",`+
		`"image_description":"The screenshot shows the error message \"ERR_4012\" and a retry butt`)
	if cm.RewriteQuery != "How do I fix error ERR_4012" || cm.Intent != types.IntentKBSearch {
		t.Fatalf("rewrite=%q intent=%q", cm.RewriteQuery, cm.Intent)
	}
	if cm.ImageDescription != `The screenshot shows the error message "ERR_4012" and a retry butt` {
		t.Fatalf("image description = %q", cm.ImageDescription)
	}
}

// A rewrite cut off by the token cap must not replace the user's query.
func TestParseOutputDropsTruncatedRewrite(t *testing.T) {
	p := &PluginQueryUnderstand{}
	cm := &types.ChatManage{}
	p.parseOutput(cm, `{"intent":"kb_search","rewrite_query":"How do I configure the retention policy for arch`)
	if cm.RewriteQuery != "" {
		t.Fatalf("truncated rewrite adopted: %q", cm.RewriteQuery)
	}
	if cm.Intent != types.IntentKBSearch {
		t.Fatalf("intent = %q", cm.Intent)
	}
}

// An unexpected intent label no longer turns retrieval off.
func TestParseOutputNormalizesIntent(t *testing.T) {
	p := &PluginQueryUnderstand{}
	for raw, want := range map[string]types.QueryIntent{
		"KB_SEARCH": types.IntentKBSearch,
		"kb-search": types.IntentKBSearch,
		"search":    "",
		"Greeting":  types.IntentGreeting,
	} {
		cm := &types.ChatManage{}
		p.parseOutput(cm, `{"rewrite_query":"q","intent":"`+raw+`"}`)
		if cm.Intent != want {
			t.Fatalf("intent %q -> %q, want %q", raw, cm.Intent, want)
		}
	}
	if !(&types.ChatManage{PipelineState: types.PipelineState{Intent: ""}}).NeedsRetrieval() {
		t.Fatal("an unknown intent must still retrieve")
	}
}

// strictChat treats RequireImageInput as the real clients do: such a call fails
// when it has no image or the model cannot read one.
type strictChat struct {
	openStreamChat
	reads   bool
	failure error
	prompts []string
}

func (m *strictChat) Chat(
	_ context.Context, messages []chat.Message, opts *chat.ChatOptions,
) (*types.ChatResponse, error) {
	last := messages[len(messages)-1]
	m.prompts = append(m.prompts, last.Content)
	if m.failure != nil {
		return nil, m.failure
	}
	if opts.RequireImageInput && (len(last.Images) == 0 || !m.reads) {
		return nil, fmt.Errorf("model m: %w", api.ErrImagesNotSent)
	}
	return &types.ChatResponse{
		Content: `{"rewrite_query":"rewritten","intent":"kb_search","image_description":"a cat"}`,
	}, nil
}

func TestQueryUnderstandKeepsOnlyDescriptionsOfReadImages(t *testing.T) {
	const image, noImage = `<images_uploaded count="1" />`, `<no_image_attached />`
	for _, tc := range []struct {
		name          string
		model         strictChat
		images        []string
		vision        bool
		markers       []string // what each call's prompt says about images
		rewrite, desc string
	}{
		{"read", strictChat{reads: true}, []string{"data:x"}, true, []string{image}, "rewritten", "a cat"},
		{"refused", strictChat{}, []string{"data:x"}, true, []string{image, noImage}, "rewritten", ""},
		{"no vision model", strictChat{}, []string{"data:x"}, false, []string{noImage}, "rewritten", ""},
		{"no picture", strictChat{}, nil, true, []string{noImage}, "rewritten", ""},
		{
			"other failure",
			strictChat{failure: errors.New("connection refused")},
			[]string{"data:x"},
			true,
			[]string{image},
			"original", "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &PluginQueryUnderstand{
				modelService: &stubModelService{model: &tc.model},
				config: &config.Config{Conversation: &config.ConversationConfig{
					RewritePromptUser: "{{query}}",
				}},
			}
			cm := &types.ChatManage{PipelineRequest: types.PipelineRequest{
				Query: "original", EnableRewrite: true, ChatModelSupportsVision: tc.vision, Images: tc.images,
			}}
			nextRan := false
			require.Nil(t, p.OnEvent(t.Context(), types.QUERY_UNDERSTAND, cm, func() *PluginError {
				nextRan = true
				return nil
			}))
			require.True(t, nextRan)
			require.Len(t, tc.model.prompts, len(tc.markers))
			for i, marker := range tc.markers {
				require.Contains(t, tc.model.prompts[i], marker)
			}
			require.Equal(t, tc.rewrite, cm.RewriteQuery)
			require.Equal(t, tc.desc, cm.ImageDescription)
		})
	}
}

// The chat handler may have had the picture analyzed before this step.
func TestQueryUnderstandKeepsAnEarlierDescription(t *testing.T) {
	p := &PluginQueryUnderstand{
		modelService: &stubModelService{model: &strictChat{}},
		config:       &config.Config{Conversation: &config.ConversationConfig{}},
	}
	cm := &types.ChatManage{PipelineRequest: types.PipelineRequest{
		Query: "original", EnableRewrite: true, Images: []string{"data:x"},
	}}
	cm.ImageDescription = "a red square"
	require.Nil(t, p.OnEvent(t.Context(), types.QUERY_UNDERSTAND, cm, func() *PluginError { return nil }))
	require.Equal(t, "rewritten", cm.RewriteQuery)
	require.Equal(t, "a red square", cm.ImageDescription)
}

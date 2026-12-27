package api

import (
	"errors"
	"fmt"
	"testing"

	"github.com/jrmatherly/ai-kb/internal/types"
)

// Multimodal turns carry pictures as image_url parts in MultiContent, so a
// strip that only cleared Images would send the same request again.
func TestStripImagesFromMessages_RemovesMultiContentImageParts(t *testing.T) {
	messages := []Message{{
		Role:   "user",
		Images: []string{"data:image/png;base64,AAA"},
		MultiContent: []MessageContentPart{
			{Type: "text", Text: "describe this"},
			{Type: "image_url", ImageURL: &ImageURL{URL: "data:image/png;base64,AAA"}},
		},
	}}

	cleaned := StripImagesFromMessages(messages)

	if cleaned[0].Images != nil {
		t.Errorf("Images = %v, want nil", cleaned[0].Images)
	}
	if len(cleaned[0].MultiContent) != 1 || cleaned[0].MultiContent[0].Type != "text" {
		t.Fatalf("MultiContent = %#v, want the text part only", cleaned[0].MultiContent)
	}
	// The caller's slice must survive: the retry is built from the same
	// messages the first attempt used.
	if len(messages[0].MultiContent) != 2 || len(messages[0].Images) != 1 {
		t.Fatalf("input mutated: %#v", messages[0])
	}
}

// An images-only turn loses MultiContent entirely rather than going out as an
// empty parts array, which some vendors reject.
func TestStripImagesFromMessages_DropsEmptiedMultiContent(t *testing.T) {
	cleaned := StripImagesFromMessages([]Message{{
		Role:    "user",
		Content: "what is this",
		MultiContent: []MessageContentPart{
			{Type: "image_url", ImageURL: &ImageURL{URL: "https://example.com/a.png"}},
		},
	}})
	if cleaned[0].MultiContent != nil {
		t.Fatalf("MultiContent = %#v, want nil", cleaned[0].MultiContent)
	}
	if cleaned[0].Content != "what is this" {
		t.Fatalf("Content = %q, want it untouched", cleaned[0].Content)
	}
}

func TestIsMultimodalNotSupportedError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "explicit wording, no status",
			err:  fmt.Errorf("this model does not support image input"),
			want: true,
		},
		{
			name: "400 rejecting the image",
			err:  &HTTPError{StatusCode: 400, Body: `{"error":"invalid content type image_url"}`},
			want: true,
		},
		{
			name: "wrapped 400 still matches",
			err: fmt.Errorf("create chat completion: %w",
				&HTTPError{StatusCode: 400, Body: "image input rejected"}),
			want: true,
		},
		{
			// The old substring test fired here: HTTPError.Error() prints the
			// status, so every 5xx mentioning an image looked like "model is
			// not multimodal" and was retried stripped.
			name: "server error mentioning an image is not a capability verdict",
			err:  &HTTPError{StatusCode: 500, Body: "image upload backend unavailable"},
			want: false,
		},
		{
			// "400" also hides inside ordinary numbers in vendor bodies.
			name: "429 whose body merely contains 400",
			err:  &HTTPError{StatusCode: 429, Body: "image exceeds 4000 px, slow down"},
			want: false,
		},
		{
			name: "unrelated failure",
			err:  fmt.Errorf("context deadline exceeded"),
			want: false,
		},
		{name: "nil", err: nil, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsMultimodalNotSupportedError(tc.err); got != tc.want {
				t.Errorf("IsMultimodalNotSupportedError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// All clients ask here before they send a call again without its pictures.
func TestShouldRetryWithoutImagesTellsTheCaller(t *testing.T) {
	refusal := &HTTPError{StatusCode: 400, Body: "image input is not supported"}
	for _, tc := range []struct {
		name  string
		opts  *Options
		err   error
		retry bool
	}{
		{"refused", nil, refusal, true},
		{"refused but required", &Options{RequireImageInput: true}, refusal, false},
		{"another failure", nil, errors.New("timeout"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			told := false
			ctx := types.WithImagesRefusedHook(t.Context(), func() { told = true })
			if got := ShouldRetryWithoutImages(ctx, tc.opts, tc.err); got != tc.retry || told != tc.retry {
				t.Fatalf("retry = %v, told = %v, want %v", got, told, tc.retry)
			}
		})
	}
	if !ShouldRetryWithoutImages(t.Context(), nil, refusal) {
		t.Fatal("a call without a hook must still be retried")
	}
}

package docparser

import (
	"strings"
	"testing"
)

func TestTextCoversImage(t *testing.T) {
	imageOnly := "![page](provider://img/1.png)\n\n   "
	if got := ApproxTextRunes(imageOnly); got != 0 {
		t.Fatalf("image-only markdown should register as 0 text runes, got %d", got)
	}
	for _, name := range []string{"[scan] kitchen photo.png", "report (1) from the kitchen on Monday (2).png"} {
		if got := ApproxTextRunes(imageToResult(name, nil).MarkdownContent + "\n\nabc (d)"); got != 7 {
			t.Fatalf("%s: text runes = %d, want 7", name, got)
		}
	}
	if got := ApproxTextRunes("hello world"); got != 11 {
		t.Fatalf("plain text rune count = %d, want 11", got)
	}
	text := strings.Repeat("a", ImageTextSufficientRunes)
	if TextCoversImage(imageOnly+text[1:]) || !TextCoversImage(imageOnly+text) {
		t.Fatal("the text must reach the threshold without the image reference")
	}
}

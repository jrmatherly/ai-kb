package docparser

import (
	"regexp"
	"strings"
)

// ImageTextSufficientRunes is the OCR-yield threshold (in runes) above which a
// standalone image is treated as text-rich enough that a VLM caption fallback
// is unnecessary. Mirrors RAGFlow's OCR>VLM cascade cutoff (~32 chars):
// text-bearing screenshots / scans are served by OCR alone, while sparse-text
// images (diagrams, photos, icons) fall back to a caption whose semantic
// description is more useful than the little text OCR found.
const ImageTextSufficientRunes = 32

// markdownImagePattern matches markdown image references so text-yield
// estimation ignores image-only content (e.g. scanned PDFs). Parsers put the
// file name into images/ references unescaped, so it can hold brackets.
var markdownImagePattern = regexp.MustCompile(`!\[.*?\]\((?:images/.*?\.\w{1,5}|[^)]*)\)`)

// ApproxTextRunes counts the runes of real text in markdown, ignoring image
// references, so scanned/image-only documents register as low-text.
func ApproxTextRunes(md string) int {
	return len([]rune(strings.TrimSpace(markdownImagePattern.ReplaceAllString(md, ""))))
}

// TextCoversImage reports whether the markdown a parser made of a picture file
// holds enough text to stand in for the picture.
func TextCoversImage(md string) bool {
	return ApproxTextRunes(md) >= ImageTextSufficientRunes
}

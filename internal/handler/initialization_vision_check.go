package handler

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"strings"
	"time"

	modelapi "github.com/jrmatherly/ai-kb/internal/models/api"
	"github.com/jrmatherly/ai-kb/internal/models/vlm"
	"github.com/jrmatherly/ai-kb/internal/types"
)

const (
	// The editor waits 65 seconds for this check (frontend/src/api/initialization).
	visionCheckTimeout = 60 * time.Second
	visionCheckPrompt  = "Describe the main shape and its color in a few words."
	visionAnswerRunes  = 200
)

// visionCheckImage draws a red square on white.
func visionCheckImage() ([]byte, error) {
	img := image.NewRGBA(image.Rect(0, 0, 128, 128))
	draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(img, image.Rect(24, 24, 104, 104), image.NewUniform(color.RGBA{R: 220, A: 255}), image.Point{}, draw.Src)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// checkVisionModelConnection sends a picture through the production vision path.
// The answer goes into the message for the user to judge: a server can ignore
// an image without an error, and models word a correct answer differently.
func (h *InitializationHandler) checkVisionModelConnection(
	ctx context.Context, model *types.Model, appID, appSecret string,
) (bool, string) {
	ctx, cancel := context.WithTimeout(ctx, visionCheckTimeout)
	defer cancel()

	picture, err := visionCheckImage()
	if err != nil {
		return false, fmt.Sprintf("Failed to draw the test picture: %v", err)
	}
	instance, err := vlm.NewVLM(vlm.ConfigFromModel(model, appID, appSecret), h.ollamaService)
	if err != nil {
		return false, fmt.Sprintf("Failed to create vision instance: %v", err)
	}
	answer, err := instance.Predict(ctx, [][]byte{picture}, visionCheckPrompt)
	if err != nil {
		hint := classifyConnectionError(err.Error())
		// The helper alone also matches a 400 that only names a "vision" model.
		if modelapi.IsMultimodalNotSupportedError(err) && strings.Contains(err.Error(), "support") {
			hint = "The model does not accept images"
		}
		return false, fmt.Sprintf("%s: %v", hint, err)
	}
	answer = strings.TrimSpace(answer)
	if answer == "" {
		return false, "The vision model gave no answer"
	}
	if runes := []rune(answer); len(runes) > visionAnswerRunes {
		answer = string(runes[:visionAnswerRunes])
	}
	return true, "Connected. The model says: " + answer
}

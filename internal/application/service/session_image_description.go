package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	chatpipeline "github.com/jrmatherly/ai-kb/internal/application/service/chat_pipeline"
	"github.com/jrmatherly/ai-kb/internal/logger"
	"github.com/jrmatherly/ai-kb/internal/models/api"
	"github.com/jrmatherly/ai-kb/internal/types"
)

// describeImages returns what the agent's vision model says about the turn's
// pictures as a block to append to the question, or "". It is for a chat model
// that takes text only, on the paths without a query understanding stage, which
// otherwise does this. Uploaded pictures, which come as storage URLs, are
// left out: any analysis of them ran at upload.
func (s *sessionService) describeImages(
	ctx context.Context, req *types.QARequest, bus types.EventBusInterface,
) string {
	var images []string
	for _, image := range req.ImageURLs {
		if strings.HasPrefix(image, "data:") {
			images = append(images, image)
		}
	}
	if len(images) == 0 || req.CustomAgent == nil || req.CustomAgent.Config.VLMModelID == "" {
		return ""
	}
	if len(chatpipeline.LooseImages(req.ImageURLs, req.Attachments)) == 0 {
		// The parsed text of an IM picture already covers it, so a failure here
		// leaves nothing unread to report.
		bus = nil
	}
	var descriptions []string
	chatpipeline.RunImageAnalysisStep(ctx, bus, req.Session.ID, func() error {
		model, err := s.modelService.GetVLMModel(ctx, req.CustomAgent.Config.VLMModelID)
		if err != nil {
			logger.Warnf(ctx, "No VLM model available for image analysis, skipping: %v", err)
			return errors.New("the vision model is not available")
		}
		prompt := buildImageAnalysisPrompt(req.Query)
		for i, image := range images {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			data := api.ResolveImageURLForOllama(image)
			if len(data) == 0 {
				logger.Warnf(ctx, "Failed to load image %d for VLM analysis", i)
				continue
			}
			description, err := model.Predict(ctx, [][]byte{data}, prompt)
			if err != nil {
				logger.Warnf(ctx, "VLM analysis failed for image %d: %v", i, err)
				continue
			}
			if description = strings.TrimSpace(description); description != "" {
				descriptions = append(descriptions, description)
			}
		}
		if failed := len(images) - len(descriptions); failed > 0 {
			return fmt.Errorf("%d of %d images could not be analyzed", failed, len(images))
		}
		return nil
	})
	if len(descriptions) == 0 {
		return ""
	}
	return "\n\n[User-uploaded image content]\n" + strings.Join(descriptions, "\n")
}

// buildImageAnalysisPrompt generates a context-aware VLM prompt based on the
// user's question. Instead of doing generic OCR + Caption separately, we do a
// single analysis call that is tailored to the user's intent.
func buildImageAnalysisPrompt(userQuery string) string {
	if strings.TrimSpace(userQuery) == "" {
		return "Analyze this image: extract key text if any, otherwise describe its main content. Answer concisely."
	}
	return fmt.Sprintf(
		"The user's question is: %s\n\nAnalyze the parts of the image relevant to the user's question. "+
			"If the image contains text, documents or tables, extract the key information relevant to the question. "+
			"If it is a natural image, screenshot or chart, describe the visual content relevant to the question. "+
			"Answer concisely and output only the analysis.",
		userQuery,
	)
}

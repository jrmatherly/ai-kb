package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/hibiken/asynq"
	"github.com/jrmatherly/ai-kb/internal/common"
	apperrors "github.com/jrmatherly/ai-kb/internal/errors"
	"github.com/jrmatherly/ai-kb/internal/infrastructure/chunker"
	"github.com/jrmatherly/ai-kb/internal/infrastructure/docparser"
	"github.com/jrmatherly/ai-kb/internal/logger"
	"github.com/jrmatherly/ai-kb/internal/types"
	"github.com/jrmatherly/ai-kb/internal/types/interfaces"
	secutils "github.com/jrmatherly/ai-kb/internal/utils"
)

const (
	temporaryDocumentDefaultTTL     = 24 * time.Hour
	temporaryDocumentInlineTokens   = 12000
	temporaryDocumentPromptBudget   = 12000
	temporaryDocumentMaxPromptParts = 16
	// defaultTemporaryDocumentImageOCRMaxPages caps how many scanned
	// pages or pictures one document may send to the VLM, bounding OCR latency.
	// Override via AIKB_CHAT_ATTACHMENT_OCR_MAX_PAGES.
	defaultTemporaryDocumentImageOCRMaxPages = 8
	// temporaryDocumentLowTextRunes is the extracted-text threshold (in runes,
	// ignoring image markdown) below which a document is treated as
	// scanned/image-only, so every picture in it counts as a page for the VLM OCR.
	temporaryDocumentLowTextRunes = 200
	// temporaryDocumentSaveReserve is the part of the task's time that image
	// understanding leaves for saving, so slow page OCR costs pages and not the
	// whole document.
	temporaryDocumentSaveReserve = 30 * time.Second
	// defaultTemporaryDocumentOCRConcurrency bounds how many page images are
	// OCR'd by the VLM at once. Multi-page scans benefit from concurrent OCR
	// (wall-clock latency drops roughly linearly); the default matches the page
	// cap so a full scan finishes in a single wave. Raising it loads the VLM
	// backend harder - tune via AIKB_CHAT_ATTACHMENT_OCR_CONCURRENCY.
	defaultTemporaryDocumentOCRConcurrency = 8
)

// temporaryDocumentImageOCRMaxPages returns the max page count OCR'd per
// document, honoring AIKB_CHAT_ATTACHMENT_OCR_MAX_PAGES.
func temporaryDocumentImageOCRMaxPages() int {
	return envPositiveInt("AIKB_CHAT_ATTACHMENT_OCR_MAX_PAGES", defaultTemporaryDocumentImageOCRMaxPages)
}

// temporaryDocumentOCRConcurrency returns the VLM OCR concurrency, honoring
// AIKB_CHAT_ATTACHMENT_OCR_CONCURRENCY.
func temporaryDocumentOCRConcurrency() int {
	return envPositiveInt("AIKB_CHAT_ATTACHMENT_OCR_CONCURRENCY", defaultTemporaryDocumentOCRConcurrency)
}

// envPositiveInt reads a positive integer from the environment, falling back to
// def when the variable is unset, non-numeric, or non-positive.
func envPositiveInt(key string, def int) int {
	if raw := strings.TrimSpace(os.Getenv(key)); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v > 0 {
			return v
		}
	}
	return def
}

var temporaryDocumentExtensions = map[string]struct{}{
	".docx": {}, ".doc": {}, ".pdf": {}, ".ppt": {}, ".pptx": {}, ".epub": {}, ".mhtml": {},
	".xmind": {},
	".xlsx":  {}, ".xls": {}, ".xlsb": {},
	".md": {}, ".markdown": {}, ".txt": {}, ".csv": {}, ".json": {}, ".xml": {}, ".yaml": {}, ".yml": {}, ".log": {}, ".html": {},
	".jpg": {}, ".jpeg": {}, ".png": {}, ".gif": {}, ".bmp": {}, ".tiff": {}, ".webp": {},
	".mp3": {}, ".wav": {}, ".m4a": {}, ".flac": {}, ".ogg": {}, ".aac": {},
}

var temporaryTextExtensions = map[string]struct{}{
	".md": {}, ".markdown": {}, ".txt": {}, ".csv": {}, ".json": {}, ".xml": {}, ".yaml": {}, ".yml": {}, ".log": {},
}

// sessionAttachmentLookup is the message-store surface Get/OpenFile need to
// authorize a parent-session temporary document after a fork. Fork copies
// attachment IDs onto the new messages but leaves the temporary_documents
// row on the parent; preview still has to work from the fork session id.
type sessionAttachmentLookup interface {
	GetSessionAttachments(ctx context.Context, sessionID string) (types.MessageAttachments, error)
}

type temporaryDocumentService struct {
	repo               interfaces.TemporaryDocumentRepository
	fileService        interfaces.FileService
	resourceCatalog    interfaces.ResourceCatalog
	documentReader     interfaces.DocumentReader
	imageResolver      *docparser.ImageResolver
	modelService       interfaces.ModelService
	tenantService      interfaces.TenantService
	taskEnqueuer       interfaces.TaskEnqueuer
	sessionAttachments sessionAttachmentLookup
}

func NewTemporaryDocumentService(
	repo interfaces.TemporaryDocumentRepository,
	fileService interfaces.FileService,
	resourceCatalog interfaces.ResourceCatalog,
	documentReader interfaces.DocumentReader,
	imageResolver *docparser.ImageResolver,
	modelService interfaces.ModelService,
	tenantService interfaces.TenantService,
	taskEnqueuer interfaces.TaskEnqueuer,
	messages interfaces.MessageRepository,
) interfaces.TemporaryDocumentService {
	return &temporaryDocumentService{
		repo: repo, fileService: fileService, resourceCatalog: resourceCatalog,
		documentReader: documentReader, imageResolver: imageResolver,
		modelService: modelService, tenantService: tenantService, taskEnqueuer: taskEnqueuer,
		sessionAttachments: messages,
	}
}

func temporaryDocumentTTL() time.Duration {
	if raw := strings.TrimSpace(os.Getenv("AIKB_CHAT_ATTACHMENT_TTL_HOURS")); raw != "" {
		if hours, err := strconv.Atoi(raw); err == nil && hours > 0 {
			return time.Duration(hours) * time.Hour
		}
	}
	return temporaryDocumentDefaultTTL
}

func (s *temporaryDocumentService) Create(
	ctx context.Context,
	tenantID uint64,
	sessionID, fileName, mimeType string,
	fileSize int64,
	reader io.Reader,
	options types.TemporaryDocumentCreateOptions,
) (*types.TemporaryDocument, error) {
	if tenantID == 0 || strings.TrimSpace(sessionID) == "" {
		return nil, apperrors.NewBadRequestError("invalid attachment scope")
	}
	safeName, valid := secutils.ValidateInput(fileName)
	if !valid {
		return nil, apperrors.NewBadRequestError("invalid characters in file name")
	}
	baseName, err := secutils.SafeFileName(safeName)
	if err != nil {
		return nil, apperrors.NewBadRequestError("unsafe file name: " + err.Error())
	}
	ext := strings.ToLower(filepath.Ext(baseName))
	resourceTenantID := options.ResourceTenantID
	if resourceTenantID == 0 {
		resourceTenantID = tenantID
	}
	if !s.supportsExtension(ctx, resourceTenantID, ext) {
		return nil, apperrors.NewBadRequestError("unsupported file type: " + ext)
	}
	maxSize := secutils.GetMaxFileSizeMB() * 1024 * 1024
	if fileSize <= 0 || fileSize > maxSize {
		return nil, apperrors.NewBadRequestError(
			fmt.Sprintf("file size must be between 1 byte and %dMB", secutils.GetMaxFileSizeMB()))
	}
	data, err := io.ReadAll(io.LimitReader(reader, maxSize+1))
	if err != nil {
		return nil, fmt.Errorf("read attachment: %w", err)
	}
	if int64(len(data)) > maxSize {
		return nil, apperrors.NewBadRequestError(
			fmt.Sprintf("file exceeds size limit of %dMB", secutils.GetMaxFileSizeMB()))
	}
	if int64(len(data)) != fileSize {
		fileSize = int64(len(data))
	}

	storageName := fmt.Sprintf("chat_attachment_%s%s", uuid.NewString()[:12], ext)
	resourceRef, err := s.fileService.SaveBytes(ctx, data, tenantID, storageName, true)
	if err != nil {
		return nil, fmt.Errorf("save attachment: %w", err)
	}
	optionsJSON, _ := json.Marshal(options)
	document := &types.TemporaryDocument{
		TenantID: tenantID, SessionID: sessionID, ResourceRef: resourceRef,
		FileName: baseName, FileType: ext, MimeType: strings.TrimSpace(mimeType), FileSize: fileSize,
		Status: types.TemporaryDocumentStatusUploaded, ExpiresAt: time.Now().Add(temporaryDocumentTTL()),
		ProcessingOptions: types.JSON(optionsJSON),
	}
	if err := s.repo.Create(ctx, document); err != nil {
		_ = s.fileService.DeleteFile(ctx, resourceRef)
		return nil, fmt.Errorf("create attachment record: %w", err)
	}
	if s.resourceCatalog != nil {
		if err := s.resourceCatalog.Bind(ctx, resourceRef, types.ResourceOwnerTemporaryDocument, document.ID, types.ResourceRelationSourceFile); err != nil {
			_ = s.repo.DeleteScoped(ctx, tenantID, sessionID, document.ID)
			_ = s.fileService.DeleteFile(ctx, resourceRef)
			return nil, fmt.Errorf("bind attachment resource: %w", err)
		}
	}
	payload, _ := json.Marshal(types.TemporaryDocumentTaskPayload{TenantID: tenantID, DocumentID: document.ID})
	queue, _ := types.QueueForTaskType(types.TypeTemporaryDocumentProcess)
	if _, err := s.taskEnqueuer.Enqueue(
		asynq.NewTask(types.TypeTemporaryDocumentProcess, payload),
		asynq.Queue(queue), asynq.MaxRetry(2), asynq.Timeout(10*time.Minute),
	); err != nil {
		_ = s.repo.MarkFailed(ctx, tenantID, document.ID, "failed to schedule document parsing")
		document.Status = types.TemporaryDocumentStatusFailed
		document.ErrorMessage = "failed to schedule document parsing"
		return document, fmt.Errorf("schedule attachment parsing: %w", err)
	}
	return document, nil
}

func (s *temporaryDocumentService) supportsExtension(ctx context.Context, tenantID uint64, ext string) bool {
	if _, ok := temporaryDocumentExtensions[ext]; ok {
		return true
	}
	if s.documentReader == nil {
		return false
	}
	var overrides map[string]string
	if tenant, err := s.tenantService.GetTenantByID(ctx, tenantID); err == nil && tenant != nil {
		overrides = tenant.ParserEngineConfig.ToOverridesMap()
	}
	engines, err := s.documentReader.ListEngines(ctx, overrides)
	if err != nil {
		return false
	}
	wanted := strings.TrimPrefix(strings.ToLower(ext), ".")
	if wanted == "" || wanted == "url" {
		return false
	}
	for _, engine := range engines {
		if !engine.Available {
			continue
		}
		for _, fileType := range engine.FileTypes {
			if strings.TrimPrefix(strings.ToLower(strings.TrimSpace(fileType)), ".") == wanted {
				return true
			}
		}
	}
	return false
}

func (s *temporaryDocumentService) Get(ctx context.Context, tenantID uint64, sessionID, documentID string) (*types.TemporaryDocument, error) {
	return s.resolveInSession(ctx, tenantID, sessionID, documentID)
}

func (s *temporaryDocumentService) OpenFile(ctx context.Context, tenantID uint64, sessionID, documentID string) (io.ReadCloser, string, error) {
	document, err := s.resolveInSession(ctx, tenantID, sessionID, documentID)
	if err != nil {
		return nil, "", err
	}
	if document == nil {
		return nil, "", fmt.Errorf("attachment not found")
	}
	file, err := s.fileService.GetFile(ctx, document.ResourceRef)
	if err != nil {
		return nil, "", err
	}
	return file, document.FileName, nil
}

// resolveInSession finds a temporary document the caller may read from this
// session. Composer uploads live on temporary_documents.session_id; forked
// history keeps the parent's document id on copied messages, so a scoped miss
// falls back to tenant+id when that id appears on this session's messages.
func (s *temporaryDocumentService) resolveInSession(
	ctx context.Context, tenantID uint64, sessionID, documentID string,
) (*types.TemporaryDocument, error) {
	document, err := s.repo.GetScoped(ctx, tenantID, sessionID, documentID)
	if err != nil || document != nil {
		return document, err
	}
	document, err = s.repo.GetByID(ctx, tenantID, documentID)
	if err != nil || document == nil {
		return document, err
	}
	if document.SessionID == sessionID {
		return document, nil
	}
	ok, authErr := s.sessionReferencesAttachment(ctx, sessionID, documentID)
	if authErr != nil {
		return nil, authErr
	}
	if !ok {
		return nil, nil
	}
	return document, nil
}

func (s *temporaryDocumentService) sessionReferencesAttachment(
	ctx context.Context, sessionID, documentID string,
) (bool, error) {
	if s == nil || s.sessionAttachments == nil || sessionID == "" || documentID == "" {
		return false, nil
	}
	attachments, err := s.sessionAttachments.GetSessionAttachments(ctx, sessionID)
	if err != nil {
		return false, fmt.Errorf("authorize forked attachment: %w", err)
	}
	for _, attachment := range attachments {
		if attachment.ID == documentID {
			return true, nil
		}
	}
	return false, nil
}

func (s *temporaryDocumentService) List(ctx context.Context, tenantID uint64, sessionID string) ([]*types.TemporaryDocument, error) {
	return s.repo.ListScoped(ctx, tenantID, sessionID)
}

func (s *temporaryDocumentService) Delete(ctx context.Context, tenantID uint64, sessionID, documentID string) error {
	document, err := s.repo.GetScoped(ctx, tenantID, sessionID, documentID)
	if err != nil || document == nil {
		return err
	}
	for _, ref := range temporaryDocumentImageRefs(document.ImageRefs) {
		_ = s.fileService.DeleteFile(ctx, ref.URL)
	}
	_ = s.fileService.DeleteFile(ctx, document.ResourceRef)
	return s.repo.DeleteScoped(ctx, tenantID, sessionID, documentID)
}

func (s *temporaryDocumentService) Process(ctx context.Context, task *asynq.Task) error {
	var payload types.TemporaryDocumentTaskPayload
	if err := json.Unmarshal(task.Payload(), &payload); err != nil {
		return fmt.Errorf("decode temporary document task: %w", err)
	}
	document, err := s.repo.GetByID(ctx, payload.TenantID, payload.DocumentID)
	if err != nil || document == nil {
		return err
	}
	if document.Status == types.TemporaryDocumentStatusReady {
		return nil
	}
	startedAt := time.Now()
	if err := s.repo.MarkProcessing(ctx, payload.TenantID, payload.DocumentID, startedAt); err != nil {
		return err
	}
	// The attachment row and file remain scoped to payload.TenantID, while
	// parser/model dependencies may belong to a verified shared-agent source.
	resourceTenantID := payload.TenantID
	var options types.TemporaryDocumentCreateOptions
	if json.Unmarshal(document.ProcessingOptions, &options) == nil && options.ResourceTenantID != 0 {
		resourceTenantID = options.ResourceTenantID
	}
	ctx = context.WithValue(ctx, types.TenantIDContextKey, resourceTenantID)
	if tenant, tenantErr := s.tenantService.GetTenantByID(ctx, resourceTenantID); tenantErr == nil && tenant != nil {
		ctx = context.WithValue(ctx, types.TenantInfoContextKey, tenant)
	}
	content, images, metadata, parseErr := s.parse(ctx, document)
	if parseErr != nil {
		retryCount, hasRetryCount := asynq.GetRetryCount(ctx)
		maxRetry, hasMaxRetry := asynq.GetMaxRetry(ctx)
		if hasRetryCount && hasMaxRetry && retryCount < maxRetry {
			logger.Warnf(ctx, "temporary document parse will retry: document_id=%s attempt=%d/%d err=%v",
				payload.DocumentID, retryCount+1, maxRetry+1, parseErr)
			return parseErr
		}
		message := parseErr.Error()
		if len(message) > 2000 {
			message = message[:2000]
		}
		_ = s.repo.MarkFailed(ctx, payload.TenantID, payload.DocumentID, message)
		logger.Errorf(ctx, "temporary document parse failed: document_id=%s err=%v", payload.DocumentID, parseErr)
		if hasRetryCount && hasMaxRetry {
			return parseErr
		}
		// Lite mode doesn't expose Asynq retry metadata in the context. Surface
		// a terminal state immediately instead of leaving the UI spinning.
		return nil
	}
	content = common.CleanInvalidUTF8(content)
	content = chunker.NormalizeLineEndings(content)
	content = docparser.NormalizeHTMLTables(content)
	lang := chunker.DetectLanguage(content)
	cfg := chunker.DefaultConfig()
	cfg.Strategy = chunker.StrategyAuto
	cfg.ChunkSize = 1600
	cfg.ChunkOverlap = 160
	parts := chunker.Split(content, cfg)
	chunks := make([]types.TemporaryDocumentChunk, 0, len(parts))
	for _, part := range parts {
		chunks = append(chunks, types.TemporaryDocumentChunk{
			Seq: part.Seq, Content: part.Content, ContextHeader: part.ContextHeader,
			Start: part.Start, End: part.End, TokenCount: chunker.ApproxTokenCount(part.EmbeddingContent(), lang),
		})
	}
	chunksJSON, _ := json.Marshal(chunks)
	imagesJSON, _ := json.Marshal(images)
	metadataJSON, _ := json.Marshal(metadata)
	return s.repo.MarkReady(ctx, payload.TenantID, payload.DocumentID, content,
		types.JSON(chunksJSON), types.JSON(imagesJSON), types.JSON(metadataJSON),
		chunker.ApproxTokenCount(content, lang), len(chunks), time.Now())
}

func (s *temporaryDocumentService) parse(ctx context.Context, document *types.TemporaryDocument) (string, []types.TemporaryDocumentImage, map[string]string, error) {
	file, err := s.fileService.GetFile(ctx, document.ResourceRef)
	if err != nil {
		return "", nil, nil, fmt.Errorf("open source file: %w", err)
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, secutils.GetMaxFileSizeMB()*1024*1024+1))
	if err != nil {
		return "", nil, nil, fmt.Errorf("read source file: %w", err)
	}
	ext := document.FileType
	var options types.TemporaryDocumentCreateOptions
	_ = json.Unmarshal(document.ProcessingOptions, &options)
	if options.ParserEngine == "" || options.ParserEngine == "auto" {
		if tenant, ok := ctx.Value(types.TenantInfoContextKey).(*types.Tenant); ok && tenant != nil {
			options.ParserEngine = tenant.ParserEngineConfig.ResolveChatParserEngine(ext)
		}
	}
	if _, ok := temporaryTextExtensions[ext]; ok && (options.ParserEngine == "" || options.ParserEngine == "auto") {
		return string(data), nil, map[string]string{"parser": "plain_text"}, nil
	}
	if docparser.IsAudioFormat(ext) {
		if options.ASRModelID == "" {
			return "", nil, nil, fmt.Errorf("audio transcription model is not configured")
		}
		asrModel, err := s.modelService.GetASRModel(ctx, options.ASRModelID)
		if err != nil {
			return "", nil, nil, fmt.Errorf("load ASR model: %w", err)
		}
		result, err := asrModel.Transcribe(ctx, data, document.FileName)
		if err != nil {
			return "", nil, nil, fmt.Errorf("transcribe audio: %w", err)
		}
		return result.Text, nil, map[string]string{"parser": "asr"}, nil
	}

	parserEngine := strings.TrimSpace(options.ParserEngine)
	if parserEngine == "auto" {
		parserEngine = ""
	}
	request := &types.ReadRequest{
		FileContent: data, FileName: document.FileName, FileType: strings.TrimPrefix(ext, "."),
		ParserEngine: parserEngine,
	}
	if tenant, ok := ctx.Value(types.TenantInfoContextKey).(*types.Tenant); ok && tenant != nil && tenant.ParserEngineConfig != nil {
		request.ParserEngineOverrides = tenant.ParserEngineConfig.ToOverridesMap()
	}
	deps := docparser.ReaderDeps{Overrides: request.ParserEngineOverrides, Remote: s.documentReader}
	if s.tenantService != nil {
		deps.WeKnoraCloudCredentials = s.tenantService.GetWeKnoraCloudCredentials
	}
	reader, err := docparser.NewReader(ctx, parserEngine, strings.TrimPrefix(ext, "."), false, deps)
	if err != nil {
		return "", nil, nil, fmt.Errorf("parse document: %w", err)
	}
	result, err := reader.Read(ctx, request)
	if err != nil {
		return "", nil, nil, fmt.Errorf("parse document: %w", err)
	}
	if result != nil && result.MarkdownContent != "" {
		result.MarkdownContent = chunker.NormalizeLineEndings(result.MarkdownContent)
		result.MarkdownContent = docparser.NormalizeHTMLTables(result.MarkdownContent)
	}
	images := make([]types.TemporaryDocumentImage, 0)
	if s.imageResolver != nil {
		updated, stored, resolveErr := s.imageResolver.ResolveAndStore(
			ctx, result, temporarySaveFileService{s.fileService}, document.TenantID,
		)
		if resolveErr != nil {
			logger.Warnf(ctx, "temporary document image resolution failed: %v", resolveErr)
		} else {
			result.MarkdownContent = updated
			for _, image := range stored {
				images = append(images, types.TemporaryDocumentImage{OriginalRef: image.OriginalRef, URL: image.ServingURL, MimeType: image.MimeType})
				if s.resourceCatalog != nil {
					_ = s.resourceCatalog.Bind(ctx, image.ServingURL, types.ResourceOwnerTemporaryDocument, document.ID, types.ResourceRelationExtractedImage)
				}
			}
		}
	}
	metadata := result.Metadata
	if metadata == nil {
		metadata = make(map[string]string)
	}
	if _, exists := metadata["parser"]; !exists {
		metadata["parser"] = "document_reader"
		if request.ParserEngine != "" {
			metadata["parser"] = request.ParserEngine
		}
	}
	content := result.MarkdownContent
	pictures := inlineImages(result.ImageRefs)
	scanned := pagesToRead(ext, options, metadata, pictures, content)
	maxOCRPages := temporaryDocumentImageOCRMaxPages()
	if options.OCRMaxPages > 0 {
		maxOCRPages = options.OCRMaxPages
	}
	pages := slices.Clone(scanned[:min(maxOCRPages, len(scanned))])
	for i := range pages {
		if at := slices.IndexFunc(images, func(image types.TemporaryDocumentImage) bool {
			return image.OriginalRef == pages[i].OriginalRef
		}); at >= 0 {
			pages[i].OriginalRef = images[at].URL // what the content links to by now
		}
	}
	ocrCtx := ctx
	if deadline, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		ocrCtx, cancel = context.WithDeadline(ctx, deadline.Add(-temporaryDocumentSaveReserve))
		defer cancel()
	}
	// Next to text pages, figures and photo pages can stay unread without an
	// error, so the text never stands in for the pictures of such a document.
	covered := !hasEnoughText(content)
	enriched, analysisErr := s.applyImageUnderstanding(ocrCtx, ext, options, data, pages, content)
	if enriched != "" {
		content = enriched
		if covered {
			metadata[types.TemporaryDocumentImageUnderstandingKey] = "vlm"
		}
	}
	// Pages that were read and hold no text still leave the ones after them unread.
	// When every page failed, image_understanding says so and no page was read.
	if len(scanned) > len(pages) && (enriched != "" || analysisErr == nil) {
		metadata[types.TemporaryDocumentOCRPagesReadKey] = strconv.Itoa(len(pages))
		metadata[types.TemporaryDocumentOCRPagesTotalKey] = strconv.Itoa(len(scanned))
	}
	if options.VLMModelID == "" || !options.ImageUnderstanding {
		if unread := len(scannedPages(metadata, pictures)); unread > 0 {
			metadata[types.TemporaryDocumentOCRPagesReadKey] = "0"
			metadata[types.TemporaryDocumentOCRPagesTotalKey] = strconv.Itoa(unread)
		}
	}
	if analysisErr != nil {
		logger.Warnf(ctx, "temporary document %s: image analysis failed: %v", document.ID, analysisErr)
		metadata[types.TemporaryDocumentImageUnderstandingKey] = types.TemporaryDocumentImageUnderstandingFailed
	}
	return content, images, metadata, nil
}

// hasEnoughText reports whether the parser found so much text that the document
// is not treated as scanned/image-only.
func hasEnoughText(content string) bool {
	return docparser.ApproxTextRunes(content) >= temporaryDocumentLowTextRunes
}

// noTextOnPage stands below a page or picture on which the vision model says it
// found no text. Without it, the chat model may take the text of the page before
// for its content. An empty reply gets none: a model that refuses a page can
// send that too.
const noTextOnPage = "[No readable text on this page or picture]"

// scannedPageName matches the file names docreader gives rendered pages
// (report_page_3.jpg). Its figures are named report_p3_img1.jpg or
// report_p3_fig1.jpg.
var scannedPageName = regexp.MustCompile(`_page_\d+\.jpg$`)

// scannedPages returns the pages that docreader rendered because they are scans.
func scannedPages(metadata map[string]string, pictures []types.ImageRef) []types.ImageRef {
	if metadata["image_source_type"] != "scanned_pdf" {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(pictures), func(ref types.ImageRef) bool {
		return !scannedPageName.MatchString(ref.OriginalRef)
	})
}

// pagesToRead returns the pictures the vision model reads as pages when the
// agent opted in: every picture of a document in which the parser found next to
// no text, else only its scanned pages.
func pagesToRead(
	ext string, options types.TemporaryDocumentCreateOptions, metadata map[string]string,
	pictures []types.ImageRef, content string,
) []types.ImageRef {
	if options.VLMModelID == "" || !options.ImageUnderstanding || docparser.IsImageFormat(ext) {
		return nil
	}
	if !hasEnoughText(content) {
		return pictures
	}
	return scannedPages(metadata, pictures)
}

// applyImageUnderstanding uses the configured VLM to turn image content into
// text. Standalone image uploads run an OCR-first cascade: OCR is attempted and
// a caption is only generated as a fallback when OCR yields little text (so a
// text-bearing screenshot costs one VLM call, while a diagram/photo falls back
// to a caption). The cascade only runs when the parsed content is text-poor, i.e.
// no dedicated OCR engine already ran. The pages picked by pagesToRead get an
// OCR-only pass to keep latency predictable. Returns the enriched content, or ""
// to keep the original content unchanged. The error says that a picture stayed
// unread; content read from the others is still returned.
func (s *temporaryDocumentService) applyImageUnderstanding(
	ctx context.Context,
	ext string,
	options types.TemporaryDocumentCreateOptions,
	fileData []byte,
	pages []types.ImageRef,
	content string,
) (string, error) {
	if options.VLMModelID == "" {
		return "", nil
	}
	var texts []string
	var err error
	switch {
	case docparser.IsImageFormat(ext):
		// A dedicated OCR parser engine may already have produced text; only
		// fall back to the VLM when the parsed content is text-poor. OCR runs
		// first and a caption is generated only if OCR comes back sparse.
		if hasEnoughText(content) || len(fileData) == 0 {
			return "", nil
		}
		pages = []types.ImageRef{{ImageData: fileData}}
		texts, err = s.understandImagesWithVLM(ctx, options.VLMModelID, pages, false, false)
		if err != nil && docparser.TextCoversImage(content) {
			logger.Warnf(ctx, "temporary document: the parser's text is used after %v", err)
			err = nil
		}
	case len(pages) > 0:
		texts, err = s.understandImagesWithVLM(ctx, options.VLMModelID, pages, true, hasEnoughText(content))
	default:
		return "", nil
	}
	return placePageTexts(content, pages, texts), err
}

// placePageTexts puts each text below the line that shows its page, so a scan
// between text pages keeps its place. Texts of pictures inside a line (in a
// table cell, say) follow at the end. Returns "" when every text is empty.
func placePageTexts(content string, pages []types.ImageRef, texts []string) string {
	if strings.Join(texts, "") == "" {
		return ""
	}
	lines := strings.Split(content, "\n")
	rest := ""
	for i, text := range texts {
		if text == "" {
			continue
		}
		link := "](" + pages[i].OriginalRef + ")"
		at := slices.IndexFunc(lines, func(line string) bool { return strings.HasSuffix(line, link) })
		if at < 0 {
			if text != noTextOnPage {
				rest += "\n\n" + text
			}
			continue
		}
		lines[at] += "\n\n" + text
	}
	return strings.TrimSpace(strings.Join(lines, "\n") + rest)
}

// understandImagesWithVLM runs an OCR-first cascade over the given image bytes
// using the configured VLM and returns one text per image. Every page is OCR'd
// (with bounded concurrency); a caption is generated only for a picture that is
// not a scanned page AND whose OCR yield is too sparse to be useful (below
// docparser.ImageTextSufficientRunes). This mirrors RAGFlow's OCR>VLM cascade:
// text-bearing images are served by OCR alone in a single round-trip, while
// diagrams/photos/icons - where OCR finds little - get a semantic caption
// instead. An error on one image does not stop the others: the extracted texts
// come back together with an error when a picture stayed unread. An OCR error
// that the caption makes up for is not one, and neither is an empty reply for a
// page of a document whose other pages hold text (besideText).
func (s *temporaryDocumentService) understandImagesWithVLM(
	ctx context.Context, vlmModelID string, images []types.ImageRef, scanned, besideText bool,
) ([]string, error) {
	model, err := s.modelService.GetVLMModel(ctx, vlmModelID)
	if err != nil {
		return nil, fmt.Errorf("load vision model: %w", err)
	}
	ocrPrompt := vlmOCRPrompt
	if scanned {
		ocrPrompt = vlmOCRScannedPDFPrompt
	}

	// Page OCR runs with bounded concurrency so multi-page scans don't pay the
	// full sequential latency of one VLM round-trip per page. Results are
	// collected per index.
	ocrResults := make([]string, len(images))
	ocrErrs := make([]error, len(images))
	var wg sync.WaitGroup
	sem := make(chan struct{}, temporaryDocumentOCRConcurrency())
	acquire := func() { sem <- struct{}{} }
	release := func() { <-sem }

	for idx, img := range images {
		wg.Add(1)
		acquire()
		go func(idx int, img []byte) {
			defer wg.Done()
			defer release()
			ocrText, ocrErr := model.Predict(ctx, [][]byte{img}, ocrPrompt)
			if ocrErr == nil {
				ocrResults[idx], ocrErr = validateOCRText(ocrText)
			}
			if ocrErr != nil {
				ocrErrs[idx] = fmt.Errorf("OCR of image %d: %w", idx, ocrErr)
			}
		}(idx, img.ImageData)
	}
	wg.Wait()

	ocrRunes := 0
	for _, t := range ocrResults {
		ocrRunes += len([]rune(t))
	}

	// Caption fallback: only when OCR came back sparse. A single caption over
	// the first image is prepended so the semantic description leads the (thin)
	// OCR text. Text-rich images skip this entirely, saving a VLM round-trip.
	if !scanned && len(images) > 0 &&
		ocrRunes < docparser.ImageTextSufficientRunes {
		c, capErr := model.Predict(ctx, [][]byte{images[0].ImageData}, buildVLMCaptionPrompt(ctx, types.VLMConfig{}))
		if caption := strings.TrimSpace(c); capErr == nil && caption != "" {
			if ocrErrs[0] != nil {
				logger.Warnf(ctx, "temporary document: caption used after %v", ocrErrs[0])
				ocrErrs[0] = nil
			}
			ocrResults[0] = strings.TrimSpace(caption + "\n\n" + ocrResults[0])
		} else if capErr != nil {
			ocrErrs = append(ocrErrs, fmt.Errorf("caption: %w", capErr))
		} else if ocrRunes == 0 {
			ocrErrs = append(ocrErrs, errors.New("the vision model returned no caption"))
		}
	}

	if besideText || slices.ContainsFunc(ocrResults, func(text string) bool { return text != "" }) {
		// Next to pages that were read, an empty reply is a blank page.
		for i, err := range ocrErrs {
			var invalid *ocrValidationError
			switch {
			case errors.As(err, &invalid) && invalid.reason == ocrReasonEmpty:
				logger.Warnf(ctx, "temporary document: page treated as blank: %v", err)
				ocrErrs[i] = nil
			case scanned && err == nil && ocrResults[i] == "":
				ocrResults[i] = noTextOnPage
			}
		}
	}
	return ocrResults, errors.Join(ocrErrs...)
}

// inlineImages returns the parsed image refs that carry their bytes.
func inlineImages(refs []types.ImageRef) []types.ImageRef {
	return slices.DeleteFunc(slices.Clone(refs), func(ref types.ImageRef) bool { return len(ref.ImageData) == 0 })
}

func (s *temporaryDocumentService) ResolveForPrompt(ctx context.Context, tenantID uint64, sessionID string, documentIDs []string, query string) (*types.TemporaryDocumentPromptResult, error) {
	result := &types.TemporaryDocumentPromptResult{}
	if len(documentIDs) > types.MaxTemporaryAttachmentsPerMessage {
		return nil, fmt.Errorf("a message can use at most %d attachments", types.MaxTemporaryAttachmentsPerMessage)
	}
	perDocumentBudget := temporaryDocumentPromptBudget
	if len(documentIDs) > 0 {
		perDocumentBudget = temporaryDocumentPromptBudget / len(documentIDs)
	}
	seen := make(map[string]struct{}, len(documentIDs))
	for _, documentID := range documentIDs {
		if _, duplicate := seen[documentID]; duplicate {
			continue
		}
		seen[documentID] = struct{}{}
		document, err := s.resolveInSession(ctx, tenantID, sessionID, documentID)
		if err != nil {
			return nil, err
		}
		if document == nil {
			return nil, fmt.Errorf("attachment %s was not found in this session", documentID)
		}
		if document.Status != types.TemporaryDocumentStatusReady {
			if document.Status == types.TemporaryDocumentStatusFailed {
				return nil, fmt.Errorf("attachment %s failed to parse: %s", document.FileName, document.ErrorMessage)
			}
			return nil, fmt.Errorf("attachment %s is still being processed", document.FileName)
		}
		content, selected, total := selectTemporaryDocumentContentWithBudget(document, query, perDocumentBudget)
		result.Attachments = append(result.Attachments, types.MessageAttachment{
			ID: document.ID, URL: document.ResourceRef, FileName: document.FileName,
			FileType: document.FileType, FileSize: document.FileSize, Content: content,
			ContentMode: map[bool]string{true: "full", false: "selected_chunks"}[selected == total],
			TokenCount:  document.TokenCount, SelectedChunks: selected, TotalChunks: total,
		})
		attachment := &result.Attachments[len(result.Attachments)-1]
		attachment.ImagesUnread = document.ImageUnderstanding() == types.TemporaryDocumentImageUnderstandingFailed
		attachment.ImagesRead = picturesCovered(document)
		attachment.OCRPagesRead, attachment.OCRPagesTotal = document.OCRPages()
		// Image-type attachments always expose their image so vision models can
		// see it directly; text documents only attach extracted images when the
		// question is visual, to avoid gratuitous multimodal latency.
		if docparser.IsImageFormat(document.FileType) || isVisualDocumentQuery(query) {
			refs := temporaryDocumentImageRefs(document.ImageRefs)
			for _, image := range refs {
				if image.URL != "" && len(result.ImageURLs) < 4 {
					result.ImageURLs = append(result.ImageURLs, image.URL)
					attachment.ImagesSent++
				}
			}
			attachment.ImagesAttached = attachment.ImagesSent > 0 && attachment.ImagesSent == len(refs)
		}
	}
	return result, nil
}

// picturesCovered reports whether the document's text stands in for its
// pictures: the vision model read them, or a parser engine read a picture file.
func picturesCovered(document *types.TemporaryDocument) bool {
	if result := document.ImageUnderstanding(); result != "" {
		return result != types.TemporaryDocumentImageUnderstandingFailed
	}
	return docparser.IsImageFormat(document.FileType) && docparser.TextCoversImage(document.Content)
}

func selectTemporaryDocumentContent(document *types.TemporaryDocument, query string) (string, int, int) {
	return selectTemporaryDocumentContentWithBudget(document, query, temporaryDocumentPromptBudget)
}

func selectTemporaryDocumentContentWithBudget(document *types.TemporaryDocument, query string, budget int) (string, int, int) {
	var chunks []types.TemporaryDocumentChunk
	_ = json.Unmarshal(document.Chunks, &chunks)
	if budget <= 0 {
		budget = temporaryDocumentPromptBudget
	}
	if len(chunks) == 0 || (document.TokenCount <= temporaryDocumentInlineTokens && document.TokenCount <= budget) {
		return document.Content, len(chunks), len(chunks)
	}
	terms := temporaryDocumentQueryTerms(query)
	type rankedChunk struct {
		chunk types.TemporaryDocumentChunk
		score int
	}
	ranked := make([]rankedChunk, 0, len(chunks))
	for _, part := range chunks {
		text := strings.ToLower(part.ContextHeader + "\n" + part.Content)
		score := 0
		for _, term := range terms {
			score += strings.Count(text, term) * (1 + len([]rune(term))/2)
		}
		ranked = append(ranked, rankedChunk{chunk: part, score: score})
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].score == ranked[j].score {
			return ranked[i].chunk.Seq < ranked[j].chunk.Seq
		}
		return ranked[i].score > ranked[j].score
	})
	selected := make([]types.TemporaryDocumentChunk, 0, temporaryDocumentMaxPromptParts)
	tokens := 0
	for _, candidate := range ranked {
		if len(selected) >= temporaryDocumentMaxPromptParts {
			break
		}
		if tokens > 0 && tokens+candidate.chunk.TokenCount > budget {
			continue
		}
		selected = append(selected, candidate.chunk)
		tokens += candidate.chunk.TokenCount
	}
	sort.Slice(selected, func(i, j int) bool { return selected[i].Seq < selected[j].Seq })
	var builder strings.Builder
	for _, part := range selected {
		if builder.Len() > 0 {
			builder.WriteString("\n\n---\n\n")
		}
		if part.ContextHeader != "" {
			builder.WriteString(part.ContextHeader)
			builder.WriteString("\n\n")
		}
		builder.WriteString(strings.TrimSpace(part.Content))
	}
	return builder.String(), len(selected), len(chunks)
}

// temporarySaveFileService makes images extracted from an expiring chat
// document use temporary storage without changing the shared ImageResolver API.
// Embedded interface methods forward to the original service.
type temporarySaveFileService struct{ interfaces.FileService }

func (s temporarySaveFileService) SaveBytes(ctx context.Context, data []byte, tenantID uint64, fileName string, _ bool) (string, error) {
	return s.FileService.SaveBytes(ctx, data, tenantID, fileName, true)
}

func temporaryDocumentQueryTerms(query string) []string {
	query = strings.ToLower(strings.TrimSpace(query))
	seen := make(map[string]struct{})
	var terms []string
	for _, field := range strings.FieldsFunc(query, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsPunct(r) }) {
		if len([]rune(field)) < 2 {
			continue
		}
		if _, ok := seen[field]; !ok {
			seen[field] = struct{}{}
			terms = append(terms, field)
		}
	}
	runes := []rune(query)
	for i := 0; i+1 < len(runes); i++ {
		if unicode.Is(unicode.Han, runes[i]) && unicode.Is(unicode.Han, runes[i+1]) {
			term := string(runes[i : i+2])
			if _, ok := seen[term]; !ok {
				seen[term] = struct{}{}
				terms = append(terms, term)
			}
		}
	}
	return terms
}

func isVisualDocumentQuery(query string) bool {
	lower := strings.ToLower(query)
	// The Chinese markers are figure/image, table, screenshot, page and layout.
	for _, marker := range []string{
		"\u56fe", "\u8868\u683c", "\u622a\u56fe", "\u9875\u9762", "\u6392\u7248", "chart",
		"figure", "diagram", "image", "layout",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func temporaryDocumentImageRefs(raw types.JSON) []types.TemporaryDocumentImage {
	var images []types.TemporaryDocumentImage
	_ = json.Unmarshal(raw, &images)
	return images
}

func (s *temporaryDocumentService) CleanupExpired(ctx context.Context) error {
	for {
		documents, err := s.repo.ListExpired(ctx, time.Now(), 100)
		if err != nil {
			return err
		}
		if len(documents) == 0 {
			return nil
		}
		for _, document := range documents {
			if err := s.Delete(ctx, document.TenantID, document.SessionID, document.ID); err != nil {
				logger.Warnf(ctx, "cleanup temporary document failed: document_id=%s err=%v", document.ID, err)
			}
		}
		if len(documents) < 100 {
			return nil
		}
	}
}

package types

// KnowledgeProcessOverrides stores per-upload parse config overrides in knowledge metadata.
type KnowledgeProcessOverrides struct {
	// SummaryEnabled defaults to true when omitted for backward compatibility.
	SummaryEnabled           *bool                     `json:"summary_enabled,omitempty"`
	ParserEngineRules        []ParserEngineRule        `json:"parser_engine_rules,omitempty"`
	ChunkingConfig           *ChunkingConfig           `json:"chunking_config,omitempty"`
	EnableMultimodel         *bool                     `json:"enable_multimodel,omitempty"`
	VLMConfig                *VLMConfig                `json:"vlm_config,omitempty"`
	ASRConfig                *ASRConfig                `json:"asr_config,omitempty"`
	QuestionGenerationConfig *QuestionGenerationConfig `json:"question_generation_config,omitempty"`
	GraphEnabled             *bool                     `json:"graph_enabled,omitempty"`
	// ImageAttrsEnabled overrides the knowledge base's attribute-observed image
	// pipeline switch for this one document. nil keeps the knowledge base's
	// setting.
	ImageAttrsEnabled *bool `json:"image_attrs_enabled,omitempty"`
	// ImageVectorEnabled overrides image vector indexing for this document.
	// It does not change the KB-wide retrieval setting or embedding model.
	ImageVectorEnabled *bool `json:"image_vector_enabled,omitempty"`
	// ImageActions overrides rows of the attribute->work table for this document
	// (merged per action key on top of the knowledge base's table).
	// nil keeps the knowledge base's setting.
	ImageActions  *ImageActionsConfig `json:"image_actions,omitempty"`
	ExtractConfig *ExtractConfig      `json:"extract_config,omitempty"`
	// ParserEngineOverrides passes key-value configuration to docreader parsers
	// (e.g. pdf_force_scanned=true). Merged with workspace-level overrides in the
	// parse pipeline. Only document options count (IsDocumentParserOption).
	ParserEngineOverrides map[string]string `json:"parser_engine_overrides,omitempty"`
}

// IsDocumentParserOption reports whether one document may set this parser option.
// The options are merged over the workspace's parser settings, secrets
// included, so an address accepted here would receive them.
func IsDocumentParserOption(key string) bool {
	switch key {
	case "pdf_force_scanned", "xlsx_first_row_as_header", "anydoc_extract_images",
		"mineru_enable_formula", "mineru_enable_table", "mineru_enable_ocr",
		"mineru_parse_method", "mineru_language",
		"mineru_cloud_enable_formula", "mineru_cloud_enable_table", "mineru_cloud_enable_ocr",
		"mineru_cloud_language",
		"odl_markdown_with_html",
		"paddleocr_vl_use_seal_recognition", "paddleocr_vl_use_chart_recognition",
		"paddleocr_vl_cloud_use_seal_recognition", "paddleocr_vl_cloud_use_chart_recognition":
		return true
	}
	return false
}

// EffectiveProcessConfig is the merged view used by the parse pipeline.
type EffectiveProcessConfig struct {
	SummaryEnabled           bool
	ChunkingConfig           ChunkingConfig
	EnableMultimodel         bool
	VLMConfig                VLMConfig
	ASRConfig                ASRConfig
	QuestionGenerationConfig QuestionGenerationConfig
	GraphEnabled             bool
	ImageAttrsEnabled        bool
	ImageVectorEnabled       bool
	ImageActions             ImageActionsConfig
	ExtractConfig            ExtractConfig
}

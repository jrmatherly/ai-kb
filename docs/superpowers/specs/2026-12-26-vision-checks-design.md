# Vision calls and vision checks: findings and design

Date: 2026-12-26. Status: approved in outline by Jason (all three steps in one pull request, endpoint and SDK method removed); implementation plan in `docs/superpowers/plans/2026-12-26-vision-checks.md`.

## Goal

AI KB never presents text as a reading of an image that the model did not receive, and "Test connection" says whether a vision model reads images.

## Owner's decisions

1. One pull request covers all three steps, before the next release.
2. The multimodal test endpoint, its unused frontend function and its SDK method are removed, not repaired.

## Findings

"Run" means executed on 2026-12-26 against a local fake server; "read" means traced in the code.

| # | Finding | Where | Checked |
| --- | --- | --- | --- |
| 1 | When a model rejects an image, every remote protocol client resends the messages without it and returns the answer as a success. A fake model that refuses images got a second, text-only request, and its answer "I see a cat" was returned with no error | the retry sites, two each in `internal/models/api/{openaicompletions,openairesponses,anthropicmessages,googlegenai}/client.go` | run for all four protocols: two calls, the second without the image, no error |
| 2 | Document processing stores captions and OCR text from that call as searchable chunks. Temporary documents, chat image uploads and the agent's image describer use the same call | `image_multimodal.go:392,410`, `image_action_loop.go`, `temporary_document.go`, `session/image_upload.go`, `agent_service.go` | read |
| 3 | A model whose compat has `supports_multi_content: false` gets its image parts flattened away before the first request, without a log line. The same fake got one text-only call and its answer was returned | `contentParts` in `openaicompletions/request.go` | run |
| 4 | "Test connection" for a vision model sends the text "test" through the chat check, which also treats most 400 answers as connected. It said "Connected, model available" for a model that refuses images and for one that answers 400 to everything | `ModelEditorDialog.vue` case `vllm`, `checkChatModelConnection` | run |
| 5 | `POST /initialization/multimodal/test` only runs the document reader. The model, key and bucket are never used, `caption` and `ocr` are always empty, and it reports success | `testMultimodalWithDocReader` | run |
| 6 | Nothing calls that endpoint. The frontend function has no caller, and the SDK method failed on every call until jrmatherly/ai-kb#62 | `frontend/src/api/initialization/index.ts`, `client/initialization.go` | read |
| 7 | When only the caption fails, the processing trace says `no_extracted_content` and no `outcome`, as if the image had been empty. A failed OCR is marked as failed | `image_multimodal.go:420-434` | read |
| 8 | A chat turn with a picture sends it with the question rewrite, through the chat client. After a refusal the reply to the text-only retry is used, and its `image_description` is stored as the caption of the user's picture. Upstream still does this | `chat_pipeline/query_understand.go:109-147` | read |
| 9 | The model debugger sends a real image, but finding 1 applies to it, for vision models and for chat models tested with an image | `DebugModel` in `internal/handler/model.go` | read |

Upstream: finding 1 to 3 fixed in Tencent/WeKnora@175747df9 (2026-12-16; its other 50 files are unrelated), finding 4 in Tencent/WeKnora@db548e054 (2026-11-10, timeout later raised from 30 to 60 seconds). Finding 5 is still there and was reported in Tencent/WeKnora#74.

## Design

1. **A vision call requires its image.** `api.Options` gets `RequireImageInput`. With it set, a client neither retries without images nor flattens them; the call fails with the model's own error. Every VLM call sets it, and so does the debugger when a chat model is tested with an image. Ordinary chat does not, and keeps its text fallback: there the conversation goes on and the user sees the answer next to their picture. A failed caption is marked in the trace like a failed OCR. The question rewrite of a chat turn asks once more as text after a refusal, so the turn keeps its rewrite and intent, and discards the image description.
2. **A vision check that sends an image.** `POST /initialization/remote/check` accepts `modelType` (`KnowledgeQA`, the default, or `VLLM`). `VLLM` sends a generated picture, a red square on white, through the production VLM path and needs a non-empty answer. Any error, 400 included, means not available.
3. **The answer is shown.** An old server can ignore an image without an error, and no check on our side can tell. So the result carries the model's own description of the picture, and the editor shows it. We do not match the answer against "red" or "square": models word it differently or answer in another language, and a working model would be refused.
4. **The endpoint goes.** The vision check covers the model, `POST /system/storage-engine-check` and the storage backend tests cover the storage.

## What users notice

- A knowledge base whose vision model cannot read images gets no image descriptions where it had invented ones. The document still completes. The error is in its processing trace and the server log; the app has no other notice for it.
- Descriptions stored before the fix stay until the documents are parsed again. The server log line `does not support multimodal, retrying without images` shows that a fallback happened, but ordinary chat writes the same line.
- "Test connection" can now fail for vision models that passed before, and takes as long as one real answer, up to 60 seconds. The editor waits 65 seconds for it instead of the usual 30.

## Not in scope

- A notice in the app when images of a document failed.
- Finding and reparsing documents that already hold invented descriptions.
- "Test connection" for a chat model with the vision switch on stays a text check. The model debugger tests it with an image.
- Upstream's metering, thinking options for VLM calls, image `detail` and grayscale changes.

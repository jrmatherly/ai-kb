# Vision Checks Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A vision call fails instead of answering without its image, "Test connection" sends a real image to vision models, and the multimodal test endpoint that tests nothing is gone.

**Architecture:** One option on the shared model client (`RequireImageInput`) switches off both ways an image can be dropped, and the VLM adapter sets it on every call. The vision check is a new function behind the existing `remote/check` endpoint that runs the production VLM path. The old endpoint is deleted last.

**Tech Stack:** Go 1.26 (Gin, testify), Vue 3 with TypeScript, `node --test`, swag.

**Spec:** `docs/superpowers/specs/completed/2026-12-26-vision-checks-design.md`

## Global Constraints

- Branch `fix/vision-checks` from `main`, after jrmatherly/ai-kb#62 is merged: Task 3 edits lines that it adds.
- Prefix Go commands with `GOTOOLCHAIN=go1.26.12`. The `client/` module supports Go 1.24.
- English only, no em dashes, Go lines up to 120 characters. Comments state a non-obvious why.
- Ordinary chat keeps its retry without images, and so does the question rewrite of a chat turn. Only the image description is discarded.
- `docs/docs.go`, `docs/swagger.json` and `docs/swagger.yaml` change only through `make docs`.
- Copy deleted upstream-derived files to `private/removed/<path>` first. This plan deletes functions, not files, so nothing is copied.
- In `CHANGELOG.md` write the upstream commits below in the `owner/repo@sha` form of the lines around them. Everywhere else `scripts/rebrand/check-repo.sh` rejects that form; `scripts/validate.sh` does not run it, so run it before each push.
- Upstream code is adapted, never cherry-picked: English text, our error types, no metering.
- Signed commits, `type(scope): subject`, ending with the attribution line in force.

## Review Focus

1. A model that rejects images during document processing: no caption or OCR chunk is stored, the trace says that the image failed, the document still completes. Task 1, `TestProcessImageStoresNothingWhenTheModelRefusesImages`.
2. A picture in an ordinary chat with a text-only model: the chat still answers. Task 1, `TestChatStillRetriesWithoutImages`.
3. A vision model behind a server that fails for another reason (wrong key, unknown model, no answer in time): the check says so and shows the server's message. Task 2, `TestVisionCheck`.
4. A saved vision model tested without retyping its key, including one with the Ollama interface: the stored key and interface are used, and the base URL is still required. Task 2, `TestVisionCheckUsesTheStoredModel`.
5. A chat turn with a picture whose vision model refuses it: the question is still rewritten, and no description is stored with the message. Task 1, `TestQueryUnderstandDropsTheDescriptionOfARefusedImage`.
6. An older client that sends no `modelType`, or a wrong one: the chat check runs as before, or a 400 names the allowed values. Task 2, `TestRemoteCheckModelType`.

---

### Task 1: Vision calls never drop their image

**Files:**

- Modify: `internal/models/api/options.go`, `internal/models/api/images.go`
- Modify: `internal/models/api/{openaicompletions,openairesponses,anthropicmessages,googlegenai}/client.go` (two retry sites each)
- Modify: `internal/models/api/openaicompletions/request.go` (`buildBody`)
- Modify: `internal/models/vlm/vlm.go`, `remote_api.go`, `ollama.go`, `weknoracloud.go`
- Modify: `internal/handler/model.go` (`DebugModel`, chat case)
- Modify: `internal/application/service/image_multimodal.go:420-434` (outcome of a failed caption)
- Modify: `internal/application/service/chat_pipeline/query_understand.go` (`OnEvent`)
- Modify: `website-docs/03-features/02-knowledge-base.md:217`, `CHANGELOG.md`
- Test: `internal/models/vlm/required_image_test.go` (create), `internal/models/api/openaicompletions/image_fallback_test.go` (create), `internal/handler/model_debug_images_test.go`, `internal/application/service/image_ocr_validation_test.go`, `internal/application/service/chat_pipeline/query_understand_test.go`

**Interfaces:**

- Produces:
  - `api.Options.RequireImageInput bool` with tag `json:"-"`
  - `func api.ShouldRetryWithoutImages(opts *api.Options, err error) bool`
  - `var api.ErrImagesNotSent = errors.New("the model's settings do not allow image input")`, which `api.IsMultimodalNotSupportedError` reports as true
  - `func requireImage(images [][]byte) error` in package `vlm`

- [ ] **Step 1: Write the failing VLM test** in `internal/models/vlm/required_image_test.go`

One fake server counts requests, answers 400 `{"error":{"message":"this model does not support image input"}}` to a body with an image, and answers any other body with a valid completion for that protocol saying `a cat`. Look for the base64 of `testPNG` in the body, since each protocol names the image field differently.

```go
func TestVisionCallFailsWhenTheModelRefusesTheImage(t *testing.T) {
	for _, protocol := range []string{
		"openai-completions", "openai-responses", "anthropic-messages", "google-generative-ai",
	} {
		t.Run(protocol, func(t *testing.T) {
			// Config{Provider: "generic", Spec: &types.ModelSpecOverride{API: protocol}, ...}
			got, err := v.Predict(t.Context(), [][]byte{testPNG}, "describe")
			require.ErrorContains(t, err, "does not support image input")
			require.Empty(t, got)
			require.EqualValues(t, 1, calls.Load())
		})
	}
}

func TestVisionCallFailsWhenTheSettingsFlattenImages(t *testing.T) {
	// Spec.Compat: {"supports_multi_content": false}
	_, err := v.Predict(t.Context(), [][]byte{testPNG}, "describe")
	require.ErrorIs(t, err, api.ErrImagesNotSent)
	require.Zero(t, calls.Load())
}

func TestVisionCallNeedsImageBytes(t *testing.T) {
	// for RemoteAPIVLM, OllamaVLM and WeKnoraCloudVLM
	for _, images := range [][][]byte{nil, {}, {nil}, {{}}} {
		_, err := v.Predict(t.Context(), images, "describe")
		require.Error(t, err)
	}
}
```

The `generic` vendor accepts all four overrides. On `main` each case returns `a cat` after two calls, and the flattened case after one (run on 2026-12-26).

- [ ] **Step 2: Write the tests that pin today's chat behavior** in `internal/models/api/openaicompletions/image_fallback_test.go`

```go
func TestChatStillRetriesWithoutImages(t *testing.T) {
	// same fake server, Chat and ChatStream with opts nil and &api.Options{}
	require.NoError(t, err)
	require.EqualValues(t, 2, calls.Load())
}
```

- [ ] **Step 3: Write the failing debugger test.** Let `debugImageChat.ChatStream` keep its options in a new field `opts`, then assert in a new test that `opts.RequireImageInput` is true after `runImageDebug` with image data and false without.

- [ ] **Step 4: Write the failing document test**, `TestProcessImageStoresNothingWhenTheModelRefusesImages`, with the harness of `TestImageOCRRejectsInvalidContentBeforePersistence` and a fake VLM whose `Predict` returns `errors.New("this model does not support image input")`. The task returns nil. A failed OCR call alone is already covered there (`request failure`).

| Payload | Chunks | `out["outcome"]` | `out["skipped"]` |
| --- | --- | --- | --- |
| caption only, refused | 0 | `failed` | `caption_failed` |
| caption and OCR, both refused | 0 | `failed` | `ocr_failed` |
| caption refused, OCR returns text | 1 | `partial_failure` | unset |

- [ ] **Step 5: Write the failing chat test**, `TestQueryUnderstandDropsTheDescriptionOfARefusedImage`, through `OnEvent` with a fake chat model. It returns `errors.New("this model does not support image input")` for a call with images and, without, a valid reply with a rewritten question and `image_description: "a cat"`. Assert two calls, `RequireImageInput` true on the first, `RewriteQuery` from the second reply, an empty `ImageDescription`, and that `next` ran. A second case with an error that is not about images makes one call and keeps the original question, as today.

- [ ] **Step 6: Run them**

Run: `GOTOOLCHAIN=go1.26.12 go test ./internal/models/... ./internal/handler ./internal/application/service/... -run 'VisionCall|ChatStillRetries|Debug|ProcessImageStoresNothing|QueryUnderstandDrops'`
Expected: the vision, debugger and chat tests FAIL. Of the document cases, "caption only" and "OCR returns text" FAIL (`outcome` unset) and "both refused" PASSES. `TestChatStillRetriesWithoutImages` PASSES.

- [ ] **Step 7: Implement**

- `ShouldRetryWithoutImages` is `IsMultimodalNotSupportedError(err)` unless `opts` is non-nil with `RequireImageInput`. Use it at all eight retry sites.
- `buildBody` returns `ErrImagesNotSent`, wrapped with the model name, when `RequireImageInput` is set and `SupportsMultiContent` is false.
- `requireImage` returns an error unless at least one entry has bytes. Call it first in all three `Predict` methods.
- `RemoteAPIVLM.Predict` sets `RequireImageInput: true`.
- `DebugModel` sets `chatOpts.RequireImageInput = len(fileBytes) > 0`.
- In `image_multimodal.go` a set `out["caption_error"]` counts as a failure next to `ocr_status == "failed"`.
- `query_understand.go`: the call sets `RequireImageInput: useImages`. If it fails with images and `api.IsMultimodalNotSupportedError(err)`, call once more without them and clear `chatManage.ImageDescription` after `parseOutput`.

- [ ] **Step 8: Run the tests again, then the whole packages**

Run: `GOTOOLCHAIN=go1.26.12 go test ./internal/models/... ./internal/handler ./internal/application/service/...`
Expected: PASS.

- [ ] **Step 9: Update the docs.** In `02-knowledge-base.md:217`, where a failed OCR is described, add that a failed image description records `caption_error`, with `outcome=failed` and `skipped=caption_failed` when nothing else was read and `outcome=partial_failure` otherwise. Add the changelog line under `## [Unreleased]`, `### Bug Fixes`:

> - **FIXED**: A vision model that refuses an image no longer answers without it. Before, the server resent only the text, and invented image descriptions could be stored with documents and chat messages. Such an image now stays without a description, the error is in the document's processing trace, and the document still completes. Check knowledge bases whose vision model cannot read images, choose another model and parse their documents again. Ordinary chat still falls back to text. Adopted in part from upstream `175747df9`.

- [ ] **Step 10: Commit** `fix(models): fail a vision call instead of dropping its image`

---

### Task 2: "Test connection" sends an image to vision models

**Files:**

- Create: `internal/handler/initialization_vision_check.go`, `internal/handler/initialization_vision_check_test.go`
- Modify: `internal/handler/initialization.go` (`ModelTestRequest`, `fillSecretsFromStoredModel`, `CheckRemoteModel` and its godoc)
- Modify: `frontend/src/api/initialization/index.ts` (`checkRemoteModel`), `frontend/src/components/ModelEditorDialog.vue`
- Modify: `client/initialization.go` (`CheckRemoteModel` comment), `website-docs/04-api/02-api-model-system.md`, `website-docs/03-features/06-models.md`, `CHANGELOG.md`, `docs/` through `make docs`
- Test: `frontend/src/components/modelEditorFlow.test.ts`

**Interfaces:**

- Consumes: Task 1, without which the check can pass on a text-only answer.
- Produces:
  - `ModelTestRequest.ModelType types.ModelType` with tag `json:"modelType,omitempty" enums:"KnowledgeQA,VLLM"`
  - `func (h *InitializationHandler) checkVisionModelConnection(ctx context.Context, model *types.Model, appID, appSecret string) (bool, string)`
  - frontend: `checkRemoteModel` accepts `modelType?: 'KnowledgeQA' | 'VLLM'`

- [ ] **Step 1: Write the failing server tests.** They go through `CheckRemoteModel` with a fake model server; allow `127.0.0.1` with `SSRF_WHITELIST` and `ResetSSRFWhitelistForTest`, as `mcp_oauth_test.go` does.

```go
func TestVisionCheck(t *testing.T) {
	for _, tc := range []struct {
		name, body string // the model server's answer
		status     int
		available  bool
		message    string // must be contained in the result's message
	}{
		{"reads the image", completion("A red square"), 200, true, "A red square"},
		{"refuses images", `{"error":{"message":"this model does not support image input"}}`, 400, false, "does not support image input"},
		{"unknown model", `{"error":{"message":"model not found"}}`, 400, false, "model not found"},
		{"wrong key", `{"error":{"message":"invalid api key"}}`, 401, false, "Authentication failed"},
		{"empty answer", completion("  "), 200, false, "no answer"},
		// and one case whose request context ends before the server answers:
		// not available, message contains "Connection timed out"
	} { /* modelType VLLM; also assert that the request held a PNG that image/png decodes */ }
}

func TestVisionCheckUsesTheStoredModel(t *testing.T) {
	// modelId only, no apiKey: the server receives the stored key.
	// A stored VLLM row with interface_type "ollama" and no interfaceType in the
	// request: fillSecretsFromStoredModel sets req.InterfaceType to "ollama". Call that
	// function directly here, since the handler under test has no Ollama service.
}

func TestRemoteCheckModelType(t *testing.T) {
	// "" and "KnowledgeQA": the request holds no image, and a 400 "max_tokens"
	// answer still counts as available. "Embedding": HTTP 400, message
	// "modelType must be KnowledgeQA or VLLM", and no request to the model server.
}
```

- [ ] **Step 2: Extend the editor test.** In the loop `connection tests use unsaved form values without saving` add `assert.equal(f.requests[0].modelType, type === 'vllm' ? 'VLLM' : undefined)`. Add one test: for `vllm`, a result `{ available: true, message: 'Connected. The model says: a red square' }` puts that message in `remoteMessage`; for `chat` the text stays `model.editor.connectionSuccess`. The harness compiles only the script, so also match the source: the success block that shows `remoteMessage`, and the 65000 timeout in `api/initialization/index.ts`.

- [ ] **Step 3: Run both**

Run: `GOTOOLCHAIN=go1.26.12 go test ./internal/handler -run 'VisionCheck|RemoteCheckModelType'` and `cd frontend && node --test src/components/modelEditorFlow.test.ts`
Expected: FAIL (unknown field or model reported available; `modelType` undefined).

- [ ] **Step 4: Implement the server side**

- `CheckRemoteModel`: an empty `ModelType` becomes `KnowledgeQA`; anything but the two values is a 400. Pass the type to `fillSecretsFromStoredModel` and `buildTestModel`, then pick the check by type.
- `fillSecretsFromStoredModel`: for `VLLM` with an empty `InterfaceType`, do not take the early return, and copy the stored row's `InterfaceType` when that row is a `VLLM` model. The base URL stays required. With the Ollama interface the call goes to the server's own Ollama, as in production.
- `checkVisionModelConnection`: 60 second timeout, `vlm.NewVLM(vlm.ConfigFromModel(...), h.ollamaService)`, a generated 128x128 white PNG with an 80x80 square in RGB 220,0,0 from (24,24), prompt `Describe the main shape and its color in a few words.`
- Messages: success `Connected. The model says: <answer>`, the answer trimmed and cut to 200 runes; empty answer `The vision model gave no answer`; error `<classifyConnectionError hint>: <error>`.

- [ ] **Step 5: Implement the frontend side.** The `vllm` case sends `modelType: 'VLLM'`; its two comment lines go. `checkRemoteModel` passes `{ timeout: 65000 }` to `post` for `VLLM`, because `utils/request.ts` ends every request after 30 seconds. On success `remoteMessage` is `result.message` for `vllm` when there is one, and the existing text for every other type. The template shows `remoteMessage` only after a failure today: add a success block to `.connection-feedback`, for `vllm` only, with the same `connection-result__details` element.

- [ ] **Step 6: Run the tests again.** Same commands as Step 3. Expected: PASS.

- [ ] **Step 7: Update docs.** Add `modelType` to the request table and the `remote/check` row in `02-api-model-system.md`; say in `06-models.md` that "Test connection" sends a generated picture to vision models and shows the answer, so the reader can see whether it was read; mention `modelType` in the SDK comment. Run `make docs`, then `GOTOOLCHAIN=go1.26.12 go test ./docs/...`. Expected: PASS, and the Swagger diff shows only `modelType` and the changed description.

- [ ] **Step 8: Add the changelog line** under `### Bug Fixes`

> - **FIXED**: "Test connection" for a vision model sends a small picture and shows what the model says about it. Before, it sent only text and reported a model that cannot read images as connected. `POST /initialization/remote/check` does this for `"modelType":"VLLM"`; without it the chat check runs as before. Adopted in part from upstream `db548e054`.

- [ ] **Step 9: Commit** `fix(models): send an image when testing a vision model`

---

### Task 3: Remove the multimodal test endpoint

**Files:**

- Modify: `internal/handler/initialization.go`: delete `testMultimodalForm`, `TestMultimodalFunction`, `testMultimodalWithDocReader`, the `documentReader` field and its constructor parameter, and imports that become unused
- Modify: `internal/router/routes_infra.go:127`, `internal/router/model_test_secrets_test.go:143` (nine arguments instead of ten), `internal/tracing/langfuse/middleware.go:101`
- Modify: `frontend/src/api/initialization/index.ts` (`testMultimodalFunction`), `frontend/src/i18n/locales/en-US.ts` (`error.initialization.testFailed`)
- Modify: `client/initialization.go` (`TestMultimodalFunction` and its imports; `ModelCheckResult.UnmarshalJSON` reads only `available`), `client/initialization_test.go` (`TestMultimodalFunctionSendsForm`, `TestMultimodalResultReadsSuccess`)
- Modify: `website-docs/01-getting-started/03-quickstart.md`, `website-docs/03-features/06-models.md`, `website-docs/04-api/02-api-model-system.md`, `website-docs/05-clients/03-go-sdk.md`, `CHANGELOG.md`, `docs/` through `make docs`
- Test: `internal/router/model_test_secrets_test.go`

**Interfaces:**

- Consumes: Task 2, which the docs name as the replacement.
- Produces: `NewInitializationHandler` without `documentReader`. The container resolves it by type, so `internal/container` does not change.

- [ ] **Step 1: Write the failing test**, `TestMultimodalTestRouteIsGone`, with the engine that `internal/router/model_test_secrets_test.go` builds: a system administrator's `POST /api/v1/initialization/multimodal/test` gets 404.

- [ ] **Step 2: Run it.** `GOTOOLCHAIN=go1.26.12 go test ./internal/router -run TestMultimodalTestRouteIsGone`. Expected: FAIL.

- [ ] **Step 3: Delete the code listed above.** Before deleting the i18n key, `rg -n "error.initialization.testFailed" frontend/src` must show only the function being removed.

- [ ] **Step 4: Update the docs and run `make docs`.** Delete the endpoint's section and mentions. Where a page listed it among the checks, point to `remote/check` with `modelType` `VLLM` and to the storage checks.

- [ ] **Step 5: Fix the changelog.** Replace the `TestMultimodalFunction` line that jrmatherly/ai-kb#62 added (it was never released) with:

> - **BREAKING**: `POST /initialization/multimodal/test` and the Go SDK's `TestMultimodalFunction` are removed. The endpoint reported success without calling the vision model or the storage. Use `POST /initialization/remote/check` with `"modelType":"VLLM"` for the model and `POST /system/storage-engine-check` for the storage.

- [ ] **Step 6: Check that nothing is left**

Run: `rg -n -i 'multimodal/test|testMultimodal' -g '!CHANGELOG.md' -g '!docs/superpowers/**' -g '!website-docs/homepage/out/**'`
Expected: only `TestMultimodalTestRouteIsGone`.

- [ ] **Step 7: Run the tests.** `GOTOOLCHAIN=go1.26.12 go test ./internal/... ./docs/...`, `cd client && go test ./...`, `cd cli && go test ./...`, `cd frontend && npm run type-check && npm test`. Expected: PASS.

- [ ] **Step 8: Commit** `refactor(models)!: remove the multimodal test endpoint`

---

### Task 4: Check it live, record it, open the pull request

**Files:**

- Modify: `.upstream-review/reviews/2026-12-26-review.md`, `.claude/skills/upstream-review/SKILL.md` ("Upstream behavior we removed on purpose")
- Move: this plan and its spec to `completed/` with `git mv`

- [ ] **Step 1: Live check** on the dev stack (`./scripts/dev.sh start --minio --no-langfuse`, backend with `SERVER_PORT=8081`, Vite with `VITE_DEV_PROXY_TARGET=http://localhost:8081`) and a loopback fake model server with two models: `sees` answers a request with an image with `A red square`, `blind` answers it with 400 `this model does not support image input` and answers text with `a cat`.

| Do | Expect |
| --- | --- |
| Editor, vision model `sees`, Test connection | success showing "A red square" |
| Editor, vision model `blind`, Test connection | failure showing the server's message |
| Editor, chat model `blind`, Test connection | connected, as before |
| Upload a PNG to a knowledge base with `blind` | the document completes, no chunk contains `a cat`, the processing trace has `outcome: failed` and the server's message |
| Upload the same PNG with `sees` | a caption chunk contains `A red square` |
| Model debugger, `blind` with an image | an error, not an answer |
| Chat with a picture, `blind` as the vision model | the chat answers, and the stored message has no caption |

- [ ] **Step 2: Stop the dev stack** and the fake server, and delete any file that holds the test login.

- [ ] **Step 3: Record the adoption.** Add `175747df9` and `db548e054` to the review table as ADAPT and make its "Four commits" six, with what was left out (VLM thinking options, metering, HTTP error wrapping for Ollama and the cloud adapter, the truncation option). Note the chat turn fix, which upstream does not have. Add one line to the skill's list: the multimodal test endpoint is gone, and upstream hunks to it are dropped.

- [ ] **Step 4: Run** `GOTOOLCHAIN=go1.26.12 scripts/validate.sh --base main`. Expected: `✓ validate passed`.

- [ ] **Step 5: Move the plan and the spec** to `completed/` with `git mv` and correct the plan path in the spec, commit `docs(upstream): record the vision check adoption`, push, and open the pull request with the user-visible changes from the spec under `## Blast Radius`.

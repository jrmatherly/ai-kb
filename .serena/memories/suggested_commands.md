# Commands (run from repo root)

Checks for a change: `scripts/validate.sh` (`.claude/skills/validate/SKILL.md`). Release steps: `.claude/rules/ci-release.md`.

- `make dev-start` infra containers; `make dev-app` backend with Air; `make dev-frontend` Vite; `make dev-stop|dev-restart|dev-logs|dev-status` (all wrap `scripts/dev.sh`).
- `make build` -> `./ai-kb`; `make build-lite` -> `./ai-kb-lite` (frontend copied to `./web` and served from disk, `AIKB_WEB_DIR` overrides); `run-lite` needs `.env.lite`.
- One Go area: `go test ./internal/<pkg>`; whole module without docreader: `go test $(go list ./... | grep -v /docreader/)`; desktop: `go test -tags desktop ./internal/container`; anydoc engine: `make anydoc-lib` first, then `-tags anydoc`.
- docreader: `uv run --project docreader python -m unittest discover -s docreader/tests -p "test_*.py" -v`; server `uv run --project docreader python -m docreader.main` (gRPC :50051).
- Regenerate: `make docs` (swagger), `make model-catalog-generate`, `make -C docreader proto`.
- Migrations: `make migrate-up|migrate-down|migrate-version|migrate-create|migrate-force|migrate-goto` (wrap `scripts/migrate.sh`).
- `scripts/model_catalog_diff.py` compares the catalog with models.dev (dev aid only).
- Darwin: `sed -i ''` (BSD sed needs the empty suffix).
- Live retriever round trips, skipped unless their variable is set: Milvus `AIKB_MILVUS_TEST_ADDR=127.0.0.1:19530`, Weaviate `AIKB_WEAVIATE_TEST_HOST=127.0.0.1:18080` (plain `semitechnologies/weaviate` container), Doris `AIKB_DORIS_TEST_ADDR=doris-fe:9030` inside a `golang` container on the compose network (`docker compose --profile doris up -d`), since the package needs cgo and the FE names `doris-be`. `go test -run TestLiveRoundTrip ./internal/application/repository/retriever/<engine>/`.

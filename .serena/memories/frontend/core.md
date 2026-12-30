# frontend/ traps

- npm project `knowledage-base` (upstream's spelling), version tracks root `VERSION`. i18n, TDesign registration and the checks: `.claude/rules/frontend.md`.
- `SUPPORTED_LOCALES` and `BUILT_IN_DEFAULT` in `src/i18n/resolveDefaultLocale.ts` allow only `en-US`. `src/i18n/embed.ts` holds the embed widget's own messages, so a shared string changes in both places.
- `main.ts` loads `tdesign.css` plus `tdesign-overrides.less`; `embed-main.ts` loads its own `tdesign-vue-next/es/style/index.css`.
- The embed build is `embed.html`; the nginx confs sit beside `Dockerfile` and are tested by `scripts/test_embed_nginx.py` against a built image.

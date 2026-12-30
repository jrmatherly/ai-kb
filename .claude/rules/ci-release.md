---
paths:
  - ".github/**"
  - "scripts/check-workflows.sh"
  - "scripts/validate.sh"
  - "scripts/version.py"
  - "scripts/release-preflight.py"
  - "scripts/update_tap.py"
  - "helm/Chart.yaml"
---

# CI and releases

- `scripts/check-workflows.sh` (run by `guards.yml`) enforces SHA pins with `# tag` comments, top-level `concurrency`, emoji-led workflow, job and step names, and no `mapfile` or `readarray` in a job that can run on macOS (bash 3.2). A workflow command change goes into `scripts/validate.sh` too.
- PyPI and npm publish only from tags. `docker-image.yml` also rebuilds the newest release every Monday.
- A workflow cannot `git push` a commit; CI writes through the contents API, which GitHub signs. `release-lite.yml` updates the tap `jrmatherly/homebrew-ai-kb` this way; the formulas live only there.
- The cluster's Renovate moves the chart and its four images in one update. That needs `v`-prefixed image tags and a chart that `helm.yml` publishes only after the images exist.

## Cut a product release

1. `make bump-version` (runs `scripts/release-preflight.py`, raises the Helm chart patch, one signed commit), then date the `[Unreleased]` section of `CHANGELOG.md` in a second commit. `cli/CHANGELOG.md` gets the same date when it has unreleased entries.
2. Push `main` without the tag and wait for its CI.
3. `git tag -s v<ver> -m v<ver>` and push the tag at once: `fetch.pruneTags` deletes an unpushed tag on the next fetch. It builds the images and the chart.
4. `gh workflow run release-lite.yml -R jrmatherly/ai-kb --ref main -f tag=v<ver>`: the tag does not start it. Run it before anything else lands on `main`, because it builds the head of `main` and the tag only names the release. It publishes the Lite, desktop and CLI builds, the GitHub release and the tap.

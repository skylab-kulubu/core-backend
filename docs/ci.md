# CI and the release line

Two workflows: **Checks** (`.github/workflows/checks.yml`) tests, **GHCR**
(`.github/workflows/ghcr.yml`) builds the images and deploys sandbox;
**Sürüm** (`surum.yml`) adds a release's version tags. **Inscribed**
(`inscribed.yml`) runs the News tests against a real inscribed, beside them.

## Checks

| Run | Size | What runs |
|---|---|---|
| Pull request into `main` | fast | `lint` unless only Markdown changed; the tests of the packages the change can affect |
| Pull request into `main` labelled `full-ci` | full | everything |
| Nightly 02:17 UTC, `gh workflow run checks.yml --ref <branch>` | full | everything |
| Push to `main`, pull request into `production`, push to `production` | full, or promoted | nothing again when a full run already tested the tree, else everything |

- **`scope (full|fast)`** decides and plans. Affected packages
  (`go run ./scripts/ci/testplan affected`): a changed file marks its
  package and the packages above it, then every package whose test binary
  imports one of them (`go list -test -deps`). `go.mod`, `go.sum` and any
  file outside every package except Markdown and `pdf-tools/` (the workflows,
  the Dockerfiles, `deploy/`) select every package. The packages whose tests read files above
  their directory (`internal/account` and `internal/retention` read `docs/`
  and every migration) run on any change.
- **`lint`**: `gofmt`, `go vet`, the event contract (`asyncapi.json` against the AsyncAPI parser, its examples against their schemas and the CloudEvents rule: `scripts/asyncapi`, pinned in its lockfile), the two binaries the Dockerfiles build.
  Not run when only Markdown or `pdf-tools/` changed.
- The OpenAPI document (`docs/openapi.md`, [ADR 0102](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0102-the-api-reference-lives-at-the-api-root-and-each-service-serves-its-own-openapi-document.md)), in the `lint` job: e-skylab's OpenAPI gate, pinned to a commit: `make docs` must change nothing, the document must follow the contract (Redocly), and a breaking change against the base branch is a warning and a PR comment, never red.
- **`pdf-tools`**: the PDF service (`pdf-tools/README.md`). Builds its test
  and service images, runs its pytest in the test image under the service's
  limits (read-only root, 0.5 CPU, 512 MiB, no network), then starts the
  service image the same way and asks `/healthz`, an inspect and a font
  sanitize. In a full run, and in a fast one when `pdf-tools/` or a workflow
  changed.
- **`frame`**: the frame service's image (`Dockerfile.frame`): the tests that
  run ffmpeg, run in the image against its own ffmpeg, and the service
  started once. In a full run, and in a fast one when the Dockerfile,
  `cmd/media-frame`, `internal/mediaframe` or a workflow changed.
- **`test (N)`**: the shards. `testplan plan` splits the packages by the
  last runs' timings (the `test-timings-*` Actions cache; without it, a
  second a test); a package longer than a shard's share is split by its
  test names into parts (`go test -run '^(A|B)$'`), and its last part runs
  every test the other parts do not (`-skip`), so a new test still runs.
  `testplan run` runs four units at a time, each `go test -race -count=1`,
  prints the output of what failed and fails on any skipped test (a test that
  cannot reach Docker or ffmpeg skips itself; none skips on purpose).
- The shards' ffmpeg and ffprobe (for `internal/mediaframe` and
  `internal/faststart`) are the static builds in `FFMPEG_IMAGE`, pinned by
  digest and copied out of it while Go builds; 6.1, as the frame service's
  Alpine ffmpeg. Not apt: `apt-get update` hung often enough to fail shards.
- Each shard runs one PostgreSQL 18 server; with `CORE_TEST_POSTGRES_URL` set,
  `testpostgres` gives each test a database of its own on it (created, then
  dropped with its connections). `StartMigrated` copies it from a template the
  migrations ran on once for the package; `Start` gives an empty one, for the
  tests of the migrations. Locally, without the variable, the tests of a
  package share a container of their own.
- **`gate`** is the one check to require. It fails when a job fails or is
  cancelled, and in a full run that tested when any job was skipped. After
  the shards passed it also merges their timings into the `test-timings-*`
  cache for the next plan; those steps never fail it.
- A newer push to a pull request cancels its older run, and a newer manual
  run of a branch (not `main`, not `production`) cancels that branch's older
  manual run. Pushes, the schedule and the manual runs of `main` and
  `production` are never cancelled: a release waits for its commit's run.
- Caches (Actions): the module cache by `go.sum` and the build cache (with
  the `-race` test builds) are saved by `lint` on `main`'s pushes and the
  nightly run, and every job restores them; before saving, `lint` drops the
  build cache entries its run did not use, so the cache does not grow from run
  to run; after a `go.sum` change a job
  starts from the latest module cache (`restore-keys`) instead of none. The test cache is not used
  (`-count=1`): the database and Docker tests depend on what Go does not see.

## Inscribed

`TestInscribed*` (`internal/httpx/news_inscribed_it_test.go`, build tag
`inscribedit`) run core's News workflow and publisher against the inscribed
production runs, pinned by digest (`internal/testinscribed`), on a database
and a Redis of its own, with production's settings and the `news` and `teams`
definitions production has (`internal/testinscribed/collections`; the test
signs the tokens, with a key made for the run):

- whoever is not core's publisher, whatever roles they hold, changes nothing
  on any of the collection's eleven write paths;
- a reader without a token gets what is published and nothing else: no version
  in any state before that, no News taken off or past its end, no person and
  no workflow field.

On a pull request that touches News, on such a push to `main` and every night;
about three minutes. Not a required check: neither `gate` nor a release waits for it.
When production's inscribed or a definition changes, change `Image` and
`Version`, or the file, with it.

## Promotion and the release line

A tree is **tested** when a push, schedule or manual run of Checks whose
`scope (full)` and every other job passed tested exactly that tree
(`scripts/ci/tested-tree.sh`; pull request runs test GitHub's merge commit,
so they do not count). `production` is a squash of `main`, so the tree is
compared, not the commit.

1. Merge into `main`: Checks runs full; GHCR (e-skylab's shared workflow,
   [ADR 0103](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0103-products-are-versioned-with-semver-and-a-release-tags-the-image-built-once-on-main.md)) builds the images once for linux/amd64 and linux/arm64 as
   `:sha-<7>` and `:<sha>` (SBOM, provenance, Trivy scan), next to the tests.
   `:tree-<tree>`, `:sandbox` and the sandbox deploy wait for this commit's
   `gate`: with a red Checks run none of them moves and the GHCR run fails.
   Rerun Checks, and once it is green the GHCR run's failed jobs (nothing is
   built again). `:latest` moves only with a release.
   When a manual run (`gh workflow run checks.yml --ref <branch>`) already
   tested the branch in full and the branch is squashed onto `main` unchanged
   (it was up to date with `main`), `main`'s tree is that tree: Checks
   promotes instead of testing it again.
2. Release PR into `production` (the same tree): `scope` finds the green
   full run of the tree (`main`'s push run, or the manual run `main`
   promoted from) and promotes; `gate` passes without testing again.
3. Push to `production`: GHCR's `tested` job waits until the tree is tested,
   then `image` copies `main`'s `:tree-<tree>` image to `:production`,
   `:sha-<7>` and `:<sha>` (`docker buildx imagetools create`: same digest, no
   build). The production applications pin the image by digest: the release
   wizard writes the new digest and deploys.
4. After the deploy is verified, the release wizard opens the GitHub Release
   `vX.Y.Z` on the `main` commit; `surum.yml` adds `vX.Y.Z` (and `vX.Y`, `vX`,
   `latest`) to the three images, without building ([ADR 0103](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0103-products-are-versioned-with-semver-and-a-release-tags-the-image-built-once-on-main.md)).

A hotfix (a tree `main` never had): the PR into `production` tests in full;
the push to `production` runs Checks in full again (a push run is the
evidence) and GHCR waits for it, then builds. If that run fails: fix, or
rerun Checks, then rerun GHCR. A failed or cancelled `main` run of the
released tree means the release PR tests in full, and so does the push.

# gh-media

`gh media` uploads images, videos, and ordinary attachments to public Cloudflare R2 URLs, then adds them to a GitHub issue or pull request. It uses only documented GitHub CLI/API behavior. It does not read browser cookies or use GitHub's private attachment endpoints.

The project has two parts:

- A dependency-free Go GitHub CLI extension.
- A Cloudflare Worker that authorizes short-lived R2 uploads and serves immutable public media.

## What it does

```bash
gh media attach /absolute/path/screenshot.png \
  --repo owner/repo \
  --pr 123 \
  --alt "Order ticket showing the insufficient balance error" \
  --body-file /absolute/path/comment.md \
  --json
```

The command:

1. Inspects the file and computes its SHA-256 digest.
2. Gets a five-minute, content-type-bound upload authorization from the Worker.
3. Streams the file to the Worker, which writes it to R2 and rejects any body that does
   not match the authorized MD5, then asks the Worker to verify the object metadata.
4. Checks that the public URL returns `200` with the expected `Content-Type`.
5. Creates a GitHub comment, or updates an issue/PR body.
6. Fetches the GitHub content back by ID and checks the exact media URL.
7. Marks the R2 asset referenced.

All uploaded media is public. Object URLs include a random UUID and are immutable, but they are not access-controlled.

## Commands

```text
gh media upload FILE
gh media attach FILE --pr NUMBER
gh media attach FILE --issue NUMBER
gh media append FILE --pr NUMBER --section Screenshots
gh media append FILE --issue NUMBER --section Evidence
gh media inspect ASSET_ID
gh media delete ASSET_ID
gh media auth login --endpoint URL --token-stdin
gh media auth status
```

Images render with Markdown image syntax. MP4/WebM recordings use a generated poster linked to the video; automatic posters require `ffmpeg`. PDF, ZIP, text, Markdown, and JSON files render as download links. HTML and SVG are not accepted because they can execute active content when hosted.

Use `--poster FILE` to supply an image or `--poster none` to link a video by filename. Use `--dry-run` to inspect the file and resolve the GitHub target without uploading.
Files passed with `--body-file` must be text and no larger than 64 KiB.

## Install the extension locally

```bash
make install
gh media --help
```

`gh extension install .` symlinks the checkout, so `gh media` runs the `gh-media` binary in
the repository root. That binary is whatever `go build` last produced, so rerun `make build`
after every Go change or you will keep running the old one.

After this repository has a tagged release, install its precompiled binary with:

```bash
gh extension install jekirl/gh-media
```

## Roll out to a team

Tag a release. The `release` workflow cross-compiles the platforms `gh` supports and
publishes them with build attestations, so nobody needs a Go toolchain:

```bash
git tag v0.1.0
git push origin v0.1.0
```

Each person then installs the extension and points it at the Worker. Distribute the token
through a password manager or secrets tool, never in chat or a committed file:

```bash
gh extension install jekirl/gh-media
printf '%s' "$GH_MEDIA_TOKEN" | gh media auth login \
  --endpoint https://gh-media.example.workers.dev --token-stdin
```

`gh extension upgrade media` picks up later releases.

For CI, or to skip the config file entirely, set `GH_MEDIA_ENDPOINT` and `GH_MEDIA_TOKEN`;
both override anything saved by `auth login`.

### Choosing how many tokens to issue

`API_TOKENS` is a comma-separated list, so issuing more than one costs nothing:

```bash
printf '%s' "$TOKEN_ENG,$TOKEN_DESIGN,$TOKEN_CI" | wrangler secret put API_TOKENS
```

A single shared token is the least work to hand out, but it cannot be revoked for one
person: a leaver or a compromised laptop means rotating for everyone at once, and every
upload is indistinguishable from every other. Separate tokens per team or per person make
revocation a matter of dropping one entry and re-running `secret put`. The secret holds
5 KB, which is roughly 75 tokens of 64 hex characters.

Every token carries the same authority, including `gh media delete --force`, which removes
an object that is already referenced from a GitHub comment and leaves a broken link.

## Deploy the Worker

Prerequisites: a Cloudflare account, an R2-enabled account, Bun, and a hostname for the Worker such as `media.example.com`.

1. Install dependencies and create the bucket:

   ```bash
   bun install --frozen-lockfile
   bunx wrangler login
   bunx wrangler r2 bucket create gh-media
   ```

   The Worker reaches R2 through its bucket binding, so there is no R2 API token to
   create and no access key or secret to store.

2. Create your deployment config and edit it:

   ```bash
   cp wrangler.example.jsonc wrangler.jsonc
   ```

   - Set the R2 binding `bucket_name` if you chose a different bucket.
   - Set `PUBLIC_BASE_URL` to the Worker's public custom domain.
   - Adjust the maximum file size or unreferenced-object lifetime if needed.

   `wrangler.jsonc` is gitignored so that no bucket name, public origin, or
   account identifier is committed. `wrangler.example.jsonc` is the tracked
   template; keep changes to shared settings, such as the cron schedule or the
   compatibility date, in both. Wrangler takes the account ID from `wrangler
   login`, or from `CLOUDFLARE_ACCOUNT_ID` and `CLOUDFLARE_API_TOKEN` in a
   gitignored `.env` for unattended deploys.

3. Generate a client token, save it in your password manager, and paste it when Wrangler
   prompts for the Worker's only secret:

   ```bash
   openssl rand -hex 32
   bunx wrangler secret put API_TOKENS
   ```

   `API_TOKENS` may contain comma-separated tokens during rotation. Each token must be at least 32 characters.

4. Configure the Worker custom domain in Cloudflare, then deploy:

   ```bash
   bun run deploy
   curl https://media.example.com/healthz
   ```

Uploads stream through the Worker into R2, so bucket CORS configuration is not required.
Because the upload is an ordinary request to the Worker, it is bounded by the Cloudflare
request body limit for your account plan — 100 MB on Free and Pro, 200 MB on Business.
Keep `MAX_UPLOAD_BYTES` at or below that limit.

## Configure the extension

Store the endpoint and token in the per-user config file (mode `0600`):

```bash
printf '%s' "$GH_MEDIA_TOKEN" | gh media auth login \
  --endpoint https://media.example.com \
  --token-stdin
```

`auth login` verifies the endpoint and token, and checks that the required Worker upload settings are present before saving them. `auth status` repeats that check with the saved credentials.

For automation, set `GH_MEDIA_ENDPOINT` and `GH_MEDIA_TOKEN`; they override the saved config. Set `GH_MEDIA_CONFIG` to use a non-default config path.

## Development

```bash
go test ./...
go vet ./...
bun run check
```

Run the Worker locally with `bun run dev`, which needs the `wrangler.jsonc` created in step 2 of the deploy instructions. The test suites use in-memory HTTP/R2 substitutes and do not need Cloudflare, a Wrangler config, or GitHub credentials.

The canonical agent skill is `skills/github-media/SKILL.md`. Run `scripts/sync-skills.sh` after editing it; CI checks that the `.agents` and `.claude` copies match.

## Lifecycle and deletion

The hourly Worker job removes uploads that were never attached after 24 hours by default. Referenced objects remain until explicitly deleted.

`gh media delete ASSET_ID` refuses to remove a referenced object. `--force` deletes it and knowingly leaves the GitHub link broken. Removing an R2 object cannot recall copies already fetched by clients or caches.

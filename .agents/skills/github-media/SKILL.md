---
name: github-media
description: Upload public images, videos, and attachments through the gh-media R2 service and publish them on GitHub. Use when an issue or pull request needs screenshot evidence, a recording, a generated artifact, a new media comment, or media appended to its body.
---

# GitHub Media

Use the `gh media` extension. Never read browser cookies or call GitHub's private attachment endpoints.

1. Resolve the absolute path of every file.
2. For an image or video poster, write concise alt text that describes the useful visual evidence rather than repeating the filename.
3. Put multiline explanatory text in a file and pass it with `--body-file`.
4. Create a comment with `attach`, or modify the issue/PR body with `append`.
5. Request `--json` and report both `githubUrl` and `asset.url` from the result.

Attach an image to a pull request:

```bash
gh media attach /absolute/path/screenshot.png \
  --repo owner/repo \
  --pr 123 \
  --alt "Order ticket showing the insufficient balance error" \
  --body-file /absolute/path/comment.md \
  --json
```

Attach a recording to an issue. `--poster auto` uses ffmpeg and makes the poster link to the public video:

```bash
gh media attach /absolute/path/reproduction.mp4 \
  --repo owner/repo \
  --issue 456 \
  --poster auto \
  --alt "Reproduction of the menu closing after the first click" \
  --json
```

Append evidence under a body section:

```bash
gh media append /absolute/path/screenshot.png \
  --repo owner/repo \
  --issue 456 \
  --section Screenshots \
  --alt "Settings page after saving" \
  --json
```

The CLI checks the public URL, publishes through authenticated `gh api`, reads the GitHub content back by ID, and then marks the R2 object referenced. Treat a nonzero exit as incomplete even if an upload URL was printed; the error states if GitHub publication already succeeded.

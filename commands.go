package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"
)

const maxBodyFileBytes = 64 * 1024

func (a *app) runUpload(ctx context.Context, args []string) error {
	fs := newFlagSet("upload", a.stderr)
	var flags uploadFlags
	addUploadFlags(fs, &flags)
	path, err := parseOneFile(fs, args)
	if err != nil {
		return err
	}
	info, err := inspectFile(path)
	if err != nil {
		return err
	}
	if flags.dryRun {
		return a.printDryRun(info, flags.json, "upload")
	}
	cfg, err := a.loadConfig()
	if err != nil {
		return err
	}
	service := newMediaService(cfg, a.httpClient)
	bundle, err := a.uploadMedia(ctx, service, info, flags.alt, flags.poster)
	if err != nil {
		return err
	}
	return a.printBundle(bundle, flags.json)
}

type attachFlags struct {
	uploadFlags
	repo     string
	pr       int
	issue    int
	bodyFile string
	section  string
}

type attachResult struct {
	Repository string `json:"repository"`
	Number     int    `json:"number"`
	Kind       string `json:"kind"`
	GitHubURL  string `json:"githubUrl"`
	uploadBundle
}

func (a *app) runAttach(ctx context.Context, args []string, appendBody bool) error {
	name := "attach"
	if appendBody {
		name = "append"
	}
	fs := newFlagSet(name, a.stderr)
	var flags attachFlags
	addUploadFlags(fs, &flags.uploadFlags)
	fs.StringVar(&flags.repo, "repo", "", "target repository")
	fs.IntVar(&flags.pr, "pr", 0, "pull request number")
	fs.IntVar(&flags.issue, "issue", 0, "issue number")
	fs.StringVar(&flags.bodyFile, "body-file", "", "text to place before media")
	if appendBody {
		fs.StringVar(&flags.section, "section", "Screenshots", "body section for append")
	}
	path, err := parseOneFile(fs, args)
	if err != nil {
		return err
	}
	if (flags.pr == 0) == (flags.issue == 0) {
		return errors.New("provide exactly one of --pr NUMBER or --issue NUMBER")
	}
	number := flags.issue
	kind := "issue"
	if flags.pr != 0 {
		number = flags.pr
		kind = "pull_request"
	}
	if number <= 0 {
		return errors.New("target number must be positive")
	}
	info, err := inspectFile(path)
	if err != nil {
		return err
	}
	var prefix string
	if !flags.dryRun {
		prefix, err = readBodyFile(flags.bodyFile)
		if err != nil {
			return err
		}
	}
	repo, err := a.resolveRepository(ctx, flags.repo)
	if err != nil {
		return err
	}
	target, err := a.readIssue(ctx, repo.NameWithOwner, number)
	if err != nil {
		return err
	}
	if err := validateTargetKind(target, kind); err != nil {
		return err
	}
	if flags.dryRun {
		return a.printAttachDryRun(info, flags.json, name, repo, number, kind)
	}

	cfg, err := a.loadConfig()
	if err != nil {
		return err
	}
	service := newMediaService(cfg, a.httpClient)
	bundle, err := a.uploadMedia(ctx, service, info, flags.alt, flags.poster)
	if err != nil {
		return err
	}
	content := bundle.Markdown
	if prefix != "" {
		content = strings.TrimRight(prefix, "\r\n") + "\n\n" + content
	}

	var githubURL string
	if appendBody {
		updatedBody := appendToSection(target.Body, flags.section, content)
		_, err = a.updateIssueBody(ctx, repo.NameWithOwner, number, updatedBody)
		if err != nil {
			return err
		}
		readback, err := a.readIssue(ctx, repo.NameWithOwner, number)
		if err != nil {
			return err
		}
		if err := verifyURLs(readback.Body, bundle); err != nil {
			return err
		}
		githubURL = readback.HTMLURL
	} else {
		comment, err := a.createComment(ctx, repo.NameWithOwner, number, content)
		if err != nil {
			return err
		}
		readback, err := a.readComment(ctx, repo.NameWithOwner, comment.ID)
		if err != nil {
			return err
		}
		if err := verifyURLs(readback.Body, bundle); err != nil {
			return err
		}
		githubURL = readback.HTMLURL
	}

	if _, err := service.reference(ctx, bundle.Asset.ID, githubURL); err != nil {
		return fmt.Errorf("GitHub content was published at %s, but recording the asset reference failed: %w", githubURL, err)
	}
	if bundle.Poster != nil {
		if _, err := service.reference(ctx, bundle.Poster.ID, githubURL); err != nil {
			return fmt.Errorf("GitHub content was published at %s, but recording the poster reference failed: %w", githubURL, err)
		}
	}
	result := attachResult{
		Repository:   repo.NameWithOwner,
		Number:       number,
		Kind:         kind,
		GitHubURL:    githubURL,
		uploadBundle: bundle,
	}
	if flags.json {
		return writeJSON(a.stdout, result)
	}
	fmt.Fprintln(a.stdout, githubURL)
	fmt.Fprintln(a.stdout, bundle.Asset.URL)
	if bundle.Poster != nil {
		fmt.Fprintln(a.stdout, bundle.Poster.URL)
	}
	return nil
}

func readBodyFile(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("read body file: %w", err)
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxBodyFileBytes+1))
	if err != nil {
		return "", fmt.Errorf("read body file: %w", err)
	}
	if len(data) > maxBodyFileBytes {
		return "", fmt.Errorf("body file is larger than %d KiB", maxBodyFileBytes/1024)
	}
	if !utf8.Valid(data) {
		return "", errors.New("body file must contain valid UTF-8 text")
	}
	return string(data), nil
}

func (a *app) printDryRun(info fileInfo, jsonOutput bool, operation string) error {
	value := map[string]any{
		"dryRun":    true,
		"operation": operation,
		"file":      info,
		"public":    true,
	}
	if jsonOutput {
		return writeJSON(a.stdout, value)
	}
	fmt.Fprintf(a.stdout, "Would upload %s (%s, %d bytes) to a public R2 URL.\n", info.Path, info.ContentType, info.Size)
	return nil
}

func (a *app) printAttachDryRun(info fileInfo, jsonOutput bool, operation string, repo repository, number int, kind string) error {
	value := map[string]any{
		"dryRun":     true,
		"operation":  operation,
		"file":       info,
		"public":     true,
		"repository": repo.NameWithOwner,
		"number":     number,
		"kind":       kind,
	}
	if jsonOutput {
		return writeJSON(a.stdout, value)
	}
	fmt.Fprintf(a.stdout, "Would upload %s (%s, %d bytes) and %s it to %s #%d.\n", info.Path, info.ContentType, info.Size, operation, repo.NameWithOwner, number)
	return nil
}

func (a *app) printBundle(bundle uploadBundle, jsonOutput bool) error {
	if jsonOutput {
		return writeJSON(a.stdout, bundle)
	}
	fmt.Fprintln(a.stdout, bundle.Markdown)
	return nil
}

func (a *app) runInspect(ctx context.Context, args []string) error {
	fs := newFlagSet("inspect", a.stderr)
	jsonOutput := fs.Bool("json", false, "emit JSON")
	if err := fs.Parse(reorderFlagArguments(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: gh media inspect ASSET_ID [--json]")
	}
	cfg, err := a.loadConfig()
	if err != nil {
		return err
	}
	item, err := newMediaService(cfg, a.httpClient).inspect(ctx, fs.Arg(0))
	if err != nil {
		return err
	}
	if *jsonOutput {
		return writeJSON(a.stdout, item)
	}
	fmt.Fprintf(a.stdout, "ID: %s\nURL: %s\nType: %s\nSize: %d\nState: %s\n", item.ID, item.URL, item.ContentType, item.Size, item.State)
	if item.GitHubURL != "" {
		fmt.Fprintf(a.stdout, "GitHub: %s\n", item.GitHubURL)
	}
	return nil
}

func (a *app) runDelete(ctx context.Context, args []string) error {
	fs := newFlagSet("delete", a.stderr)
	jsonOutput := fs.Bool("json", false, "emit JSON")
	force := fs.Bool("force", false, "delete an asset referenced on GitHub")
	if err := fs.Parse(reorderFlagArguments(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: gh media delete ASSET_ID [--force] [--json]")
	}
	cfg, err := a.loadConfig()
	if err != nil {
		return err
	}
	item, err := newMediaService(cfg, a.httpClient).delete(ctx, fs.Arg(0), *force)
	if err != nil {
		return err
	}
	if *jsonOutput {
		return writeJSON(a.stdout, item)
	}
	fmt.Fprintf(a.stdout, "Deleted %s (%s)\n", item.ID, item.URL)
	return nil
}

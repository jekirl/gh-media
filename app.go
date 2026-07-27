package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type app struct {
	stdout     io.Writer
	stderr     io.Writer
	stdin      io.Reader
	httpClient *http.Client
	runGH      func(context.Context, []byte, ...string) ([]byte, error)
	lookPath   func(string) (string, error)
	runCommand func(context.Context, string, ...string) error
	configPath func() (string, error)
}

func newApp(stdout, stderr io.Writer) *app {
	a := &app{
		stdout: stdout,
		stderr: stderr,
		stdin:  os.Stdin,
		httpClient: &http.Client{
			Timeout: 15 * time.Minute,
		},
		lookPath: exec.LookPath,
		configPath: func() (string, error) {
			if path := os.Getenv("GH_MEDIA_CONFIG"); path != "" {
				return path, nil
			}
			dir, err := os.UserConfigDir()
			if err != nil {
				return "", err
			}
			return filepath.Join(dir, "gh-media", "config.json"), nil
		},
	}
	a.runGH = func(ctx context.Context, input []byte, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "gh", args...)
		if input != nil {
			cmd.Stdin = strings.NewReader(string(input))
		}
		var stdout strings.Builder
		var stderr strings.Builder
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			message := strings.TrimSpace(stderr.String())
			if message == "" {
				message = err.Error()
			}
			return nil, errors.New(message)
		}
		return []byte(stdout.String()), nil
	}
	a.runCommand = func(ctx context.Context, name string, args ...string) error {
		cmd := exec.CommandContext(ctx, name, args...)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			if message := strings.TrimSpace(stderr.String()); message != "" {
				return errors.New(message)
			}
			return err
		}
		return nil
	}
	return a
}

func (a *app) run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		a.printHelp()
		return nil
	}

	switch args[0] {
	case "help", "--help", "-h":
		a.printHelp()
		return nil
	case "version", "--version":
		fmt.Fprintln(a.stdout, version)
		return nil
	case "upload":
		return a.runUpload(ctx, args[1:])
	case "attach":
		return a.runAttach(ctx, args[1:], false)
	case "append":
		return a.runAttach(ctx, args[1:], true)
	case "inspect":
		return a.runInspect(ctx, args[1:])
	case "delete":
		return a.runDelete(ctx, args[1:])
	case "auth":
		return a.runAuth(ctx, args[1:])
	default:
		return fmt.Errorf("unknown command %q; run 'gh media --help'", args[0])
	}
}

func (a *app) printHelp() {
	fmt.Fprint(a.stdout, `Upload media to R2 and attach it to a GitHub issue or pull request.

Usage:
  gh media upload FILE [flags]
  gh media attach FILE (--pr NUMBER | --issue NUMBER) [flags]
  gh media append FILE (--pr NUMBER | --issue NUMBER) [flags]
  gh media inspect ASSET_ID [--json]
  gh media delete ASSET_ID [--force] [--json]
  gh media auth login --endpoint URL [--token TOKEN | --token-stdin]
  gh media auth status

Commands:
  upload   Upload a public asset and print its Markdown
  attach   Create a new issue or PR comment containing the asset
  append   Add the asset to an issue or PR body
  inspect  Show stored asset metadata
  delete   Delete an asset from R2
  auth     Configure or inspect the Worker endpoint

Attach/append flags:
  --repo OWNER/REPO       Target repository (defaults to current repository)
  --pr NUMBER             Pull request number
  --issue NUMBER          Issue number
  --alt TEXT              Semantic image/poster description
  --poster auto|none|FILE Video poster behavior (default: auto)
  --body-file FILE        Text to place before the generated Markdown
  --section TEXT          Body section for append (default: Screenshots)
  --dry-run               Inspect the file without uploading
  --json                  Emit structured JSON

Configuration can also be supplied with GH_MEDIA_ENDPOINT and GH_MEDIA_TOKEN.
All R2 media is public at its immutable URL, even after a GitHub link is removed.
`)
}

type uploadFlags struct {
	alt    string
	poster string
	json   bool
	dryRun bool
}

func addUploadFlags(fs *flag.FlagSet, flags *uploadFlags) {
	fs.StringVar(&flags.alt, "alt", "", "semantic image description")
	fs.StringVar(&flags.poster, "poster", "auto", "video poster: auto, none, or a file path")
	fs.BoolVar(&flags.json, "json", false, "emit JSON")
	fs.BoolVar(&flags.dryRun, "dry-run", false, "inspect without uploading")
}

func parseOneFile(fs *flag.FlagSet, args []string) (string, error) {
	args = reorderFlagArguments(fs, args)
	if err := fs.Parse(args); err != nil {
		return "", err
	}
	if fs.NArg() != 1 {
		return "", errors.New("exactly one file path is required")
	}
	abs, err := filepath.Abs(fs.Arg(0))
	if err != nil {
		return "", err
	}
	return abs, nil
}

func reorderFlagArguments(fs *flag.FlagSet, args []string) []string {
	flags := make([]string, 0, len(args))
	positionals := make([]string, 0, 1)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positionals = append(positionals, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			positionals = append(positionals, arg)
			continue
		}
		flags = append(flags, arg)
		name := strings.TrimLeft(strings.SplitN(arg, "=", 2)[0], "-")
		defined := fs.Lookup(name)
		if strings.Contains(arg, "=") || defined == nil {
			continue
		}
		boolFlag, isBool := defined.Value.(interface{ IsBoolFlag() bool })
		if isBool && boolFlag.IsBoolFlag() {
			continue
		}
		if i+1 < len(args) {
			i++
			flags = append(flags, args[i])
		}
	}
	// Keep positional arguments behind -- after moving flags to the front. Apart
	// from preserving the caller's explicit --, this lets filenames beginning
	// with a dash reach FlagSet as positional arguments.
	flags = append(flags, "--")
	return append(flags, positionals...)
}

func writeJSON(w io.Writer, value any) error {
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

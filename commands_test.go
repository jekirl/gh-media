package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestAttachUploadsPublishesReadsBackThenReferences(t *testing.T) {
	t.Setenv("GH_MEDIA_ENDPOINT", "")
	t.Setenv("GH_MEDIA_TOKEN", "")
	var server *httptest.Server
	var mu sync.Mutex
	sequence := make([]string, 0)
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sequence = append(sequence, r.Method+" "+r.URL.Path)
		mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/uploads":
			if r.Header.Get("Authorization") != "Bearer "+strings.Repeat("t", 32) {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			writeTestJSON(w, http.StatusCreated, map[string]any{
				"id":        "11111111-1111-4111-8111-111111111111",
				"uploadUrl": server.URL + "/v1/uploads/11111111-1111-4111-8111-111111111111/content",
				"publicUrl": server.URL + "/m/object.png",
				"headers":   map[string]string{"Content-Type": "image/png"},
				"expiresAt": time.Now().Add(time.Minute),
			})
		case r.Method == http.MethodPut && r.URL.Path == "/v1/uploads/11111111-1111-4111-8111-111111111111/content":
			// The upload streams through the Worker now, so it must carry the bearer token.
			if r.Header.Get("Authorization") != "Bearer "+strings.Repeat("t", 32) {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/uploads/11111111-1111-4111-8111-111111111111/complete":
			writeTestJSON(w, http.StatusOK, testAsset(server.URL))
		case r.Method == http.MethodHead && r.URL.Path == "/m/object.png":
			w.Header().Set("Content-Type", "image/png")
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/assets/11111111-1111-4111-8111-111111111111/reference":
			writeTestJSON(w, http.StatusOK, testAsset(server.URL))
		default:
			http.Error(w, "unexpected", http.StatusNotFound)
		}
	}))
	defer server.Close()

	dir := t.TempDir()
	path := filepath.Join(dir, "screen.png")
	if err := os.WriteFile(path, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}, 0o600); err != nil {
		t.Fatal(err)
	}
	stdout := &bytes.Buffer{}
	stderr := &bytes.Buffer{}
	a := newApp(stdout, stderr)
	a.configPath = func() (string, error) { return filepath.Join(dir, "config.json"), nil }
	if err := a.saveConfig(config{Endpoint: server.URL, Token: strings.Repeat("t", 32)}); err != nil {
		t.Fatal(err)
	}

	var commentBody string
	a.runGH = func(_ context.Context, input []byte, args ...string) ([]byte, error) {
		switch {
		case len(args) >= 2 && args[0] == "repo" && args[1] == "view":
			mu.Lock()
			sequence = append(sequence, "GH RESOLVE REPO")
			mu.Unlock()
			return []byte(`{"nameWithOwner":"owner/repo"}`), nil
		case len(args) == 2 && args[0] == "api" && args[1] == "repos/owner/repo/issues/9":
			mu.Lock()
			sequence = append(sequence, "GH READ TARGET")
			mu.Unlock()
			return json.Marshal(githubIssue{ID: 9, HTMLURL: "https://github.com/owner/repo/issues/9"})
		case len(args) >= 3 && args[0] == "api" && args[1] == "--method" && args[2] == "POST":
			mu.Lock()
			sequence = append(sequence, "GH POST COMMENT")
			mu.Unlock()
			var payload map[string]string
			if err := json.Unmarshal(input, &payload); err != nil {
				return nil, err
			}
			commentBody = payload["body"]
			return json.Marshal(githubComment{ID: 42, Body: commentBody, HTMLURL: "https://github.com/owner/repo/issues/9#issuecomment-42"})
		case len(args) == 2 && args[0] == "api" && strings.Contains(args[1], "/issues/comments/42"):
			mu.Lock()
			sequence = append(sequence, "GH GET COMMENT")
			mu.Unlock()
			return json.Marshal(githubComment{ID: 42, Body: commentBody, HTMLURL: "https://github.com/owner/repo/issues/9#issuecomment-42"})
		default:
			return nil, fmt.Errorf("unexpected gh args: %v", args)
		}
	}

	if err := a.run(context.Background(), []string{"attach", "--issue", "9", path, "--alt", "Checkout error"}); err != nil {
		t.Fatalf("attach failed: %v; stderr=%s", err, stderr.String())
	}
	if !strings.Contains(commentBody, "![Checkout error]("+server.URL+"/m/object.png)") {
		t.Fatalf("unexpected comment body %q", commentBody)
	}
	mu.Lock()
	defer mu.Unlock()
	completeIndex := indexOf(sequence, "POST /v1/uploads/11111111-1111-4111-8111-111111111111/complete")
	targetIndex := indexOf(sequence, "GH READ TARGET")
	authorizeIndex := indexOf(sequence, "POST /v1/uploads")
	readbackIndex := indexOf(sequence, "GH GET COMMENT")
	referenceIndex := indexOf(sequence, "POST /v1/assets/11111111-1111-4111-8111-111111111111/reference")
	if targetIndex < 0 || authorizeIndex <= targetIndex || completeIndex <= authorizeIndex || readbackIndex <= completeIndex || referenceIndex <= readbackIndex {
		t.Fatalf("unexpected service sequence: %v", sequence)
	}
}

func TestUploadDryRunNeedsNoConfiguration(t *testing.T) {
	t.Setenv("GH_MEDIA_ENDPOINT", "")
	t.Setenv("GH_MEDIA_TOKEN", "")
	path := filepath.Join(t.TempDir(), "note.txt")
	if err := os.WriteFile(path, []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout := &bytes.Buffer{}
	a := newApp(stdout, io.Discard)
	if err := a.run(context.Background(), []string{"upload", path, "--dry-run"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "public R2 URL") {
		t.Fatalf("unexpected output: %s", stdout.String())
	}
}

func TestAttachChecksGitHubTargetBeforeUploading(t *testing.T) {
	path := filepath.Join(t.TempDir(), "note.txt")
	if err := os.WriteFile(path, []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		http.Error(w, "unexpected upload", http.StatusInternalServerError)
	}))
	defer server.Close()
	t.Setenv("GH_MEDIA_ENDPOINT", server.URL)
	t.Setenv("GH_MEDIA_TOKEN", strings.Repeat("t", 32))

	a := newApp(io.Discard, io.Discard)
	a.runGH = func(_ context.Context, _ []byte, args ...string) ([]byte, error) {
		if len(args) >= 2 && args[0] == "repo" && args[1] == "view" {
			return []byte(`{"nameWithOwner":"owner/repo"}`), nil
		}
		return nil, errors.New("target not found")
	}
	err := a.run(context.Background(), []string{"attach", path, "--issue", "404"})
	if err == nil || !strings.Contains(err.Error(), "read GitHub issue") {
		t.Fatalf("expected target error, got %v", err)
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("made %d upload requests before validating the target", got)
	}
}

func TestParseOneFileAllowsDashPrefixedNameAfterDoubleDash(t *testing.T) {
	fs := newFlagSet("upload", io.Discard)
	var flags uploadFlags
	addUploadFlags(fs, &flags)
	path, err := parseOneFile(fs, []string{"--dry-run", "--", "-screen.png"})
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(path) != "-screen.png" || !flags.dryRun {
		t.Fatalf("unexpected parse result: path=%q flags=%+v", path, flags)
	}
}

func TestReadBodyFileRejectsOversizedInput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "body.md")
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), maxBodyFileBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readBodyFile(path); err == nil || !strings.Contains(err.Error(), "64 KiB") {
		t.Fatalf("expected size error, got %v", err)
	}
}

func TestReadBodyFileRejectsInvalidUTF8(t *testing.T) {
	path := filepath.Join(t.TempDir(), "body.md")
	if err := os.WriteFile(path, []byte{0xff, 0xfe}, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readBodyFile(path); err == nil || !strings.Contains(err.Error(), "UTF-8") {
		t.Fatalf("expected UTF-8 error, got %v", err)
	}
}

func writeTestJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func testAsset(baseURL string) asset {
	now := time.Now()
	digest := sha256.Sum256([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0})
	return asset{
		ID:          "11111111-1111-4111-8111-111111111111",
		FileName:    "screen.png",
		ContentType: "image/png",
		Size:        12,
		SHA256:      fmt.Sprintf("%x", digest),
		URL:         baseURL + "/m/object.png",
		State:       "uploaded",
		CreatedAt:   now,
		UploadedAt:  &now,
	}
}

func indexOf(values []string, wanted string) int {
	for i, value := range values {
		if value == wanted {
			return i
		}
	}
	return -1
}

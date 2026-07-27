package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestInspectFileAndRenderImage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "screen.png")
	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}
	if err := os.WriteFile(path, png, 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := inspectFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.ContentType != "image/png" || info.Kind != kindImage || len(info.SHA256) != 64 {
		t.Fatalf("unexpected file info: %+v", info)
	}
	markdown := renderMarkdown(info, asset{URL: "https://media.example/m/a.png"}, nil, "Checkout [error]")
	if markdown != "![Checkout \\[error\\]](https://media.example/m/a.png)" {
		t.Fatalf("unexpected markdown: %s", markdown)
	}
}

func TestInspectFileRejectsExtensionMismatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not-an-image.png")
	if err := os.WriteFile(path, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := inspectFile(path)
	if err == nil || !strings.Contains(err.Error(), "do not match") {
		t.Fatalf("expected mismatch error, got %v", err)
	}
}

func TestInspectFileRejectsInvalidJSONAfterFirstChunk(t *testing.T) {
	path := filepath.Join(t.TempDir(), "large.json")
	content := `{"items":["` + strings.Repeat("x", 600) + `"]} trailing`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := inspectFile(path); err == nil || !strings.Contains(err.Error(), "invalid JSON") {
		t.Fatalf("expected invalid JSON error, got %v", err)
	}
}

func TestInspectFileAcceptsLargeJSONAndLargeNumbers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "large.json")
	content := `{"items":["` + strings.Repeat("x", 600) + `"],"large":1e400}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := inspectFile(path); err != nil {
		t.Fatalf("valid JSON was rejected: %v", err)
	}
}

func TestRenderVideoPosterLink(t *testing.T) {
	info := fileInfo{Name: "demo.mp4", Kind: kindVideo}
	markdown := renderMarkdown(
		info,
		asset{URL: "https://media.example/m/demo.mp4"},
		&asset{URL: "https://media.example/m/poster.jpg"},
		"Demo playback",
	)
	want := "[![Demo playback](https://media.example/m/poster.jpg)](https://media.example/m/demo.mp4)"
	if markdown != want {
		t.Fatalf("got %q, want %q", markdown, want)
	}
}

func TestRenderMarkdownKeepsAltTextOnOneLine(t *testing.T) {
	info := fileInfo{Name: "screen.png", Kind: kindImage}
	markdown := renderMarkdown(info, asset{URL: "https://media.example/m/screen.png"}, nil, "Checkout\nerror")
	if markdown != "![Checkout error](https://media.example/m/screen.png)" {
		t.Fatalf("unexpected markdown: %q", markdown)
	}
}

func TestUploadMediaChecksPosterBeforeUploading(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		http.Error(w, "unexpected request", http.StatusInternalServerError)
	}))
	defer server.Close()

	a := newApp(io.Discard, io.Discard)
	a.lookPath = func(string) (string, error) { return "", errors.New("not found") }
	service := newMediaService(config{Endpoint: server.URL, Token: strings.Repeat("t", 32)}, server.Client())
	_, err := a.uploadMedia(
		context.Background(),
		service,
		fileInfo{Path: "video.mp4", Name: "video.mp4", Kind: kindVideo},
		"Demo",
		"auto",
	)
	if err == nil || !strings.Contains(err.Error(), "require ffmpeg") {
		t.Fatalf("expected ffmpeg error, got %v", err)
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("made %d upload requests before checking the poster", got)
	}
}

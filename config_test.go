package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizeEndpoint(t *testing.T) {
	got, err := normalizeEndpoint("https://media.example.com/")
	if err != nil {
		t.Fatal(err)
	}
	if got != "https://media.example.com" {
		t.Fatalf("got %q", got)
	}
	for _, value := range []string{
		"http://media.example.com",
		"https://media.example.com/api",
		"https://media.example.com?token=nope",
		"https://user@media.example.com",
	} {
		if _, err := normalizeEndpoint(value); err == nil {
			t.Errorf("expected %q to be rejected", value)
		}
	}
}

func TestAuthLoginVerifiesBeforeSaving(t *testing.T) {
	t.Setenv("GH_MEDIA_ENDPOINT", "")
	t.Setenv("GH_MEDIA_TOKEN", "")
	token := strings.Repeat("t", 32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/status" || r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer server.Close()

	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	output := &bytes.Buffer{}
	a := newApp(output, io.Discard)
	a.configPath = func() (string, error) { return path, nil }
	if err := a.run(context.Background(), []string{"auth", "login", "--endpoint", server.URL, "--token", token}); err != nil {
		t.Fatal(err)
	}
	stat, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if stat.Mode().Perm() != 0o600 {
		t.Fatalf("config mode is %o", stat.Mode().Perm())
	}
}

func TestLoadConfigUsesCompleteEnvironmentWithoutReadingFile(t *testing.T) {
	t.Setenv("GH_MEDIA_ENDPOINT", "https://media.example.com")
	t.Setenv("GH_MEDIA_TOKEN", strings.Repeat("e", 32))

	a := newApp(io.Discard, io.Discard)
	a.configPath = func() (string, error) {
		return "", fmt.Errorf("config path should not be read")
	}
	cfg, err := a.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Endpoint != "https://media.example.com" || cfg.Token != strings.Repeat("e", 32) {
		t.Fatalf("unexpected config: %+v", cfg)
	}
}

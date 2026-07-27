package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The upload now carries the bearer token, so an upload URL pointing anywhere but the
// configured endpoint must be refused before the request is sent.
func TestUploadRefusesUploadURLOutsideEndpoint(t *testing.T) {
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("upload reached a host outside the configured endpoint")
		w.WriteHeader(http.StatusOK)
	}))
	defer foreign.Close()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeTestJSON(w, http.StatusCreated, map[string]any{
			"id":        "11111111-1111-4111-8111-111111111111",
			"uploadUrl": foreign.URL + "/v1/uploads/11111111-1111-4111-8111-111111111111/content",
			"publicUrl": "https://media.example.com/m/screen.png",
			"headers":   map[string]string{"Content-Type": "image/png"},
			"expiresAt": time.Now().Add(time.Minute),
		})
	}))
	defer server.Close()

	path := filepath.Join(t.TempDir(), "screen.png")
	if err := os.WriteFile(path, []byte("0123456789ab"), 0o600); err != nil {
		t.Fatal(err)
	}
	service := newMediaService(config{Endpoint: server.URL, Token: strings.Repeat("t", 32)}, server.Client())
	_, err := service.upload(context.Background(), fileInfo{
		Path:        path,
		Name:        "screen.png",
		ContentType: "image/png",
		Size:        12,
		SHA256:      strings.Repeat("a", 64),
		MD5:         "AAAAAAAAAAAAAAAAAAAAAA==",
	})
	if err == nil || !strings.Contains(err.Error(), "outside the configured endpoint") {
		t.Fatalf("expected the upload URL to be refused, got %v", err)
	}
}

func TestValidateCompletedAsset(t *testing.T) {
	info := fileInfo{
		Name:        "screen.png",
		ContentType: "image/png",
		Size:        12,
		SHA256:      strings.Repeat("a", 64),
	}
	authorization := uploadAuthorization{
		ID:        "11111111-1111-4111-8111-111111111111",
		PublicURL: "https://media.example.com/m/screen.png",
	}
	completed := asset{
		ID:          authorization.ID,
		FileName:    info.Name,
		ContentType: info.ContentType,
		Size:        info.Size,
		SHA256:      strings.ToUpper(info.SHA256),
		URL:         authorization.PublicURL,
		State:       "uploaded",
	}
	if err := validateCompletedAsset(completed, authorization, info); err != nil {
		t.Fatal(err)
	}
	completed.Size++
	if err := validateCompletedAsset(completed, authorization, info); err == nil || !strings.Contains(err.Error(), "size") {
		t.Fatalf("expected size mismatch, got %v", err)
	}
}

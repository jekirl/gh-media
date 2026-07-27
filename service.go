package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

type asset struct {
	ID           string     `json:"id"`
	FileName     string     `json:"fileName"`
	ContentType  string     `json:"contentType"`
	Size         int64      `json:"size"`
	SHA256       string     `json:"sha256"`
	URL          string     `json:"url"`
	State        string     `json:"state"`
	GitHubURL    string     `json:"githubUrl,omitempty"`
	CreatedAt    time.Time  `json:"createdAt"`
	UploadedAt   *time.Time `json:"uploadedAt,omitempty"`
	ReferencedAt *time.Time `json:"referencedAt,omitempty"`
}

type uploadAuthorization struct {
	ID        string            `json:"id"`
	UploadURL string            `json:"uploadUrl"`
	PublicURL string            `json:"publicUrl"`
	Headers   map[string]string `json:"headers"`
	ExpiresAt time.Time         `json:"expiresAt"`
}

type mediaService struct {
	endpoint string
	token    string
	client   *http.Client
}

func newMediaService(cfg config, client *http.Client) *mediaService {
	return &mediaService{endpoint: cfg.Endpoint, token: cfg.Token, client: client}
}

func (s *mediaService) status(ctx context.Context) error {
	var response struct {
		OK bool `json:"ok"`
	}
	if err := s.jsonRequest(ctx, http.MethodGet, "/v1/status", nil, &response); err != nil {
		return err
	}
	if !response.OK {
		return errors.New("Worker returned an invalid status response")
	}
	return nil
}

func (s *mediaService) upload(ctx context.Context, info fileInfo) (asset, error) {
	var authorization uploadAuthorization
	err := s.jsonRequest(ctx, http.MethodPost, "/v1/uploads", map[string]any{
		"fileName":    info.Name,
		"contentType": info.ContentType,
		"size":        info.Size,
		"sha256":      info.SHA256,
		"md5":         info.MD5,
	}, &authorization)
	if err != nil {
		return asset{}, fmt.Errorf("authorize upload: %w", err)
	}
	if authorization.ID == "" || authorization.UploadURL == "" || authorization.PublicURL == "" {
		return asset{}, errors.New("authorize upload: Worker returned an incomplete response")
	}

	file, err := os.Open(info.Path)
	if err != nil {
		return asset{}, err
	}
	defer file.Close()
	// The upload streams through the Worker, so it carries the same bearer token as the
	// management calls. Refuse to send that token anywhere but the configured endpoint.
	if !s.sameOrigin(authorization.UploadURL) {
		return asset{}, errors.New("upload media: Worker returned an upload URL outside the configured endpoint")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, authorization.UploadURL, file)
	if err != nil {
		return asset{}, err
	}
	for name, value := range authorization.Headers {
		req.Header.Set(name, value)
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	req.ContentLength = info.Size
	resp, err := s.client.Do(req)
	if err != nil {
		return asset{}, fmt.Errorf("upload media: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return asset{}, responseError("upload media", resp)
	}

	var completed asset
	if err := s.jsonRequest(ctx, http.MethodPost, "/v1/uploads/"+url.PathEscape(authorization.ID)+"/complete", nil, &completed); err != nil {
		return asset{}, fmt.Errorf("finalize upload: %w", err)
	}
	if err := validateCompletedAsset(completed, authorization, info); err != nil {
		return asset{}, fmt.Errorf("finalize upload: %w", err)
	}
	if err := s.verifyPublic(ctx, completed); err != nil {
		return asset{}, err
	}
	return completed, nil
}

func (s *mediaService) sameOrigin(raw string) bool {
	target, err := url.Parse(raw)
	if err != nil {
		return false
	}
	endpoint, err := url.Parse(s.endpoint)
	if err != nil {
		return false
	}
	return target.Scheme == endpoint.Scheme && target.Host == endpoint.Host
}

func validateCompletedAsset(completed asset, authorization uploadAuthorization, info fileInfo) error {
	switch {
	case completed.ID != authorization.ID:
		return errors.New("asset ID changed unexpectedly")
	case completed.URL != authorization.PublicURL:
		return errors.New("public URL changed unexpectedly")
	case completed.FileName != info.Name:
		return errors.New("file name changed unexpectedly")
	case completed.ContentType != info.ContentType:
		return errors.New("Content-Type changed unexpectedly")
	case completed.Size != info.Size:
		return errors.New("file size changed unexpectedly")
	case !strings.EqualFold(completed.SHA256, info.SHA256):
		return errors.New("SHA-256 changed unexpectedly")
	case completed.State != "uploaded":
		return fmt.Errorf("unexpected asset state %q", completed.State)
	default:
		return nil
	}
}

func (s *mediaService) verifyPublic(ctx context.Context, item asset) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, item.URL, nil)
	if err != nil {
		return err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("verify public asset: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("verify public asset: expected HTTP 200, got %s", resp.Status)
	}
	actual := strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0])
	if actual != item.ContentType {
		return fmt.Errorf("verify public asset: expected Content-Type %q, got %q", item.ContentType, actual)
	}
	return nil
}

func (s *mediaService) inspect(ctx context.Context, id string) (asset, error) {
	var item asset
	err := s.jsonRequest(ctx, http.MethodGet, "/v1/assets/"+url.PathEscape(id), nil, &item)
	return item, err
}

func (s *mediaService) reference(ctx context.Context, id, githubURL string) (asset, error) {
	var item asset
	err := s.jsonRequest(ctx, http.MethodPost, "/v1/assets/"+url.PathEscape(id)+"/reference", map[string]string{"githubUrl": githubURL}, &item)
	return item, err
}

func (s *mediaService) delete(ctx context.Context, id string, force bool) (asset, error) {
	var item asset
	path := "/v1/assets/" + url.PathEscape(id)
	if force {
		path += "?force=true"
	}
	err := s.jsonRequest(ctx, http.MethodDelete, path, nil, &item)
	return item, err
}

func (s *mediaService) jsonRequest(ctx context.Context, method, path string, body any, out any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.endpoint+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return responseError("Worker request", resp)
	}
	if out == nil || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out); err != nil {
		return fmt.Errorf("decode Worker response: %w", err)
	}
	return nil
}

func responseError(operation string, resp *http.Response) error {
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	var payload struct {
		Error string `json:"error"`
	}
	message := strings.TrimSpace(string(data))
	if json.Unmarshal(data, &payload) == nil && payload.Error != "" {
		message = payload.Error
	}
	if message == "" {
		message = resp.Status
	}
	return fmt.Errorf("%s: %s", operation, message)
}

package main

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

type mediaKind string

const (
	kindImage      mediaKind = "image"
	kindVideo      mediaKind = "video"
	kindAttachment mediaKind = "attachment"
)

type fileInfo struct {
	Path        string    `json:"path"`
	Name        string    `json:"name"`
	ContentType string    `json:"contentType"`
	Size        int64     `json:"size"`
	SHA256      string    `json:"sha256"`
	MD5         string    `json:"md5"`
	Kind        mediaKind `json:"kind"`
}

var supportedTypes = map[string]struct {
	contentType string
	kind        mediaKind
}{
	".png":  {"image/png", kindImage},
	".jpg":  {"image/jpeg", kindImage},
	".jpeg": {"image/jpeg", kindImage},
	".gif":  {"image/gif", kindImage},
	".webp": {"image/webp", kindImage},
	".avif": {"image/avif", kindImage},
	".mp4":  {"video/mp4", kindVideo},
	".webm": {"video/webm", kindVideo},
	".pdf":  {"application/pdf", kindAttachment},
	".zip":  {"application/zip", kindAttachment},
	".txt":  {"text/plain", kindAttachment},
	".log":  {"text/plain", kindAttachment},
	".md":   {"text/markdown", kindAttachment},
	".json": {"application/json", kindAttachment},
}

func inspectFile(path string) (fileInfo, error) {
	var result fileInfo
	stat, err := os.Stat(path)
	if err != nil {
		return result, err
	}
	if !stat.Mode().IsRegular() {
		return result, errors.New("path must point to a regular file")
	}
	if stat.Size() == 0 {
		return result, errors.New("file is empty")
	}
	ext := strings.ToLower(filepath.Ext(path))
	typeInfo, ok := supportedTypes[ext]
	if !ok {
		return result, fmt.Errorf("unsupported file type %q; use PNG, JPEG, GIF, WebP, AVIF, MP4, WebM, PDF, ZIP, text, Markdown, or JSON", ext)
	}

	file, err := os.Open(path)
	if err != nil {
		return result, err
	}
	defer file.Close()
	head := make([]byte, 512)
	n, err := io.ReadFull(file, head)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return result, err
	}
	head = head[:n]
	if err := validateMagic(ext, head); err != nil {
		return result, err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return result, err
	}
	if ext == ".json" {
		if err := validateJSON(file); err != nil {
			return result, fmt.Errorf("invalid JSON: %w", err)
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return result, err
		}
	}
	shaHash := sha256.New()
	md5Hash := md5.New()
	if _, err := io.Copy(io.MultiWriter(shaHash, md5Hash), file); err != nil {
		return result, err
	}
	return fileInfo{
		Path:        path,
		Name:        filepath.Base(path),
		ContentType: typeInfo.contentType,
		Size:        stat.Size(),
		SHA256:      hex.EncodeToString(shaHash.Sum(nil)),
		MD5:         base64.StdEncoding.EncodeToString(md5Hash.Sum(nil)),
		Kind:        typeInfo.kind,
	}, nil
}

func validateMagic(ext string, head []byte) error {
	valid := false
	switch ext {
	case ".png":
		valid = bytes.HasPrefix(head, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	case ".jpg", ".jpeg":
		valid = len(head) >= 3 && head[0] == 0xff && head[1] == 0xd8 && head[2] == 0xff
	case ".gif":
		valid = bytes.HasPrefix(head, []byte("GIF87a")) || bytes.HasPrefix(head, []byte("GIF89a"))
	case ".webp":
		valid = len(head) >= 12 && string(head[:4]) == "RIFF" && string(head[8:12]) == "WEBP"
	case ".avif":
		valid = len(head) >= 12 && string(head[4:8]) == "ftyp" && (string(head[8:12]) == "avif" || string(head[8:12]) == "avis")
	case ".mp4":
		valid = len(head) >= 12 && string(head[4:8]) == "ftyp"
	case ".webm":
		valid = bytes.HasPrefix(head, []byte{0x1a, 0x45, 0xdf, 0xa3})
	case ".pdf":
		valid = bytes.HasPrefix(head, []byte("%PDF-"))
	case ".zip":
		valid = bytes.HasPrefix(head, []byte{'P', 'K', 0x03, 0x04}) || bytes.HasPrefix(head, []byte{'P', 'K', 0x05, 0x06})
	case ".json":
		// The complete document is checked by validateJSON after this quick
		// extension check. Looking at only the first 512 bytes is insufficient.
		valid = true
	case ".txt", ".log", ".md":
		detected := http.DetectContentType(head)
		valid = strings.HasPrefix(detected, "text/plain") || len(head) == 0
	}
	if !valid {
		return fmt.Errorf("file contents do not match the %s extension", ext)
	}
	return nil
}

func validateJSON(reader io.Reader) error {
	decoder := json.NewDecoder(reader)
	decoder.UseNumber()
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	depth := 0
	if delimiter, ok := token.(json.Delim); ok {
		switch delimiter {
		case '{', '[':
			depth = 1
		default:
			return errors.New("unexpected closing delimiter")
		}
	}
	for depth > 0 {
		token, err = decoder.Token()
		if err != nil {
			return err
		}
		if delimiter, ok := token.(json.Delim); ok {
			switch delimiter {
			case '{', '[':
				depth++
			case '}', ']':
				depth--
			}
		}
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("multiple top-level values")
		}
		return err
	}
	return nil
}

type uploadBundle struct {
	Asset    asset  `json:"asset"`
	Poster   *asset `json:"poster,omitempty"`
	Markdown string `json:"markdown"`
}

func (a *app) uploadMedia(ctx context.Context, service *mediaService, info fileInfo, alt, poster string) (uploadBundle, error) {
	var result uploadBundle
	var posterInfo *fileInfo
	cleanup := func() {}
	defer func() { cleanup() }()
	if info.Kind != kindVideo && poster != "auto" {
		return result, errors.New("--poster is only valid for video files")
	}
	if info.Kind == kindVideo && poster != "none" {
		if strings.TrimSpace(poster) == "" {
			return result, errors.New("video poster must be auto, none, or an image file path")
		}
		posterPath := poster
		if poster == "auto" {
			var err error
			posterPath, cleanup, err = a.makePoster(ctx, info.Path)
			if err != nil {
				return result, err
			}
		}
		inspected, err := inspectFile(posterPath)
		if err != nil {
			return result, fmt.Errorf("inspect poster: %w", err)
		}
		if inspected.Kind != kindImage {
			return result, errors.New("video poster must be an image")
		}
		posterInfo = &inspected
	}

	if posterInfo != nil {
		posterAsset, err := service.upload(ctx, *posterInfo)
		if err != nil {
			return result, fmt.Errorf("upload poster: %w", err)
		}
		result.Poster = &posterAsset
	}
	uploadedAsset, err := service.upload(ctx, info)
	if err != nil {
		if result.Poster != nil {
			if _, cleanupErr := service.delete(ctx, result.Poster.ID, false); cleanupErr != nil {
				return result, fmt.Errorf("upload video: %w; remove uploaded poster %s: %v", err, result.Poster.ID, cleanupErr)
			}
			result.Poster = nil
		}
		return result, err
	}
	result.Asset = uploadedAsset
	result.Markdown = renderMarkdown(info, result.Asset, result.Poster, alt)
	return result, nil
}

func (a *app) makePoster(ctx context.Context, videoPath string) (string, func(), error) {
	ffmpeg, err := a.lookPath("ffmpeg")
	if err != nil {
		return "", func() {}, errors.New("automatic video posters require ffmpeg; install it or use --poster FILE/--poster none")
	}
	dir, err := os.MkdirTemp("", "gh-media-poster-*")
	if err != nil {
		return "", func() {}, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	output := filepath.Join(dir, "poster.jpg")
	if err := a.runCommand(ctx, ffmpeg, "-hide_banner", "-loglevel", "error", "-y", "-ss", "0", "-i", videoPath, "-frames:v", "1", "-q:v", "2", output); err != nil {
		cleanup()
		return "", func() {}, fmt.Errorf("generate poster: %w", err)
	}
	return output, cleanup, nil
}

func renderMarkdown(info fileInfo, asset asset, poster *asset, alt string) string {
	if alt == "" {
		alt = strings.TrimSuffix(info.Name, filepath.Ext(info.Name))
	}
	alt = escapeMarkdownText(alt)
	name := escapeMarkdownText(info.Name)
	switch info.Kind {
	case kindImage:
		return fmt.Sprintf("![%s](%s)", alt, asset.URL)
	case kindVideo:
		if poster != nil {
			return fmt.Sprintf("[![%s](%s)](%s)", alt, poster.URL, asset.URL)
		}
		return fmt.Sprintf("[%s](%s)", name, asset.URL)
	default:
		return fmt.Sprintf("[%s](%s)", name, asset.URL)
	}
}

func escapeMarkdownText(value string) string {
	value = strings.Join(strings.Fields(value), " ")
	replacer := strings.NewReplacer("\\", "\\\\", "[", "\\[", "]", "\\]")
	return replacer.Replace(value)
}

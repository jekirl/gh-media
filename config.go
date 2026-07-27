package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

type config struct {
	Endpoint string `json:"endpoint"`
	Token    string `json:"token"`
}

func (a *app) loadConfig() (config, error) {
	cfg := config{
		Endpoint: os.Getenv("GH_MEDIA_ENDPOINT"),
		Token:    os.Getenv("GH_MEDIA_TOKEN"),
	}
	if cfg.Endpoint == "" || cfg.Token == "" {
		path, err := a.configPath()
		if err != nil {
			return cfg, err
		}
		data, err := os.ReadFile(path)
		if err == nil {
			var stored config
			if err := json.Unmarshal(data, &stored); err != nil {
				return cfg, fmt.Errorf("read config: %w", err)
			}
			if cfg.Endpoint == "" {
				cfg.Endpoint = stored.Endpoint
			}
			if cfg.Token == "" {
				cfg.Token = stored.Token
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return cfg, err
		}
	}
	if cfg.Endpoint == "" || cfg.Token == "" {
		return cfg, errors.New("not configured; run 'gh media auth login --endpoint URL'")
	}
	endpoint, err := normalizeEndpoint(cfg.Endpoint)
	if err != nil {
		return cfg, err
	}
	cfg.Endpoint = endpoint
	return cfg, nil
}

func normalizeEndpoint(value string) (string, error) {
	value = strings.TrimRight(strings.TrimSpace(value), "/")
	u, err := url.Parse(value)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return "", errors.New("endpoint must be an absolute http or https URL")
	}
	if u.Scheme != "https" && u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1" {
		return "", errors.New("endpoint must use https unless it is localhost")
	}
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return "", errors.New("endpoint must be an origin without a path, query, user, or fragment")
	}
	u.Path = ""
	return u.String(), nil
}

func (a *app) saveConfig(cfg config) error {
	path, err := a.configPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(path), ".config-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

func (a *app) runAuth(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("auth requires 'login' or 'status'")
	}
	switch args[0] {
	case "login":
		fs := newFlagSet("auth login", a.stderr)
		endpoint := fs.String("endpoint", "", "Worker endpoint")
		token := fs.String("token", "", "Worker access token")
		tokenStdin := fs.Bool("token-stdin", false, "read token from standard input")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 || *endpoint == "" {
			return errors.New("usage: gh media auth login --endpoint URL [--token TOKEN | --token-stdin]")
		}
		if *token != "" && *tokenStdin {
			return errors.New("use only one of --token and --token-stdin")
		}
		if *tokenStdin {
			data, err := io.ReadAll(io.LimitReader(a.stdin, 16*1024))
			if err != nil {
				return err
			}
			*token = strings.TrimSpace(string(data))
		}
		if *token == "" {
			*token = os.Getenv("GH_MEDIA_TOKEN")
		}
		if *token == "" {
			return errors.New("provide a token with --token-stdin, --token, or GH_MEDIA_TOKEN")
		}
		normalized, err := normalizeEndpoint(*endpoint)
		if err != nil {
			return err
		}
		cfg := config{Endpoint: normalized, Token: *token}
		if err := newMediaService(cfg, a.httpClient).status(ctx); err != nil {
			return fmt.Errorf("verify Worker credentials: %w", err)
		}
		if err := a.saveConfig(cfg); err != nil {
			return err
		}
		fmt.Fprintf(a.stdout, "Configured %s\n", normalized)
		return nil
	case "status":
		cfg, err := a.loadConfig()
		if err != nil {
			return err
		}
		if err := newMediaService(cfg, a.httpClient).status(ctx); err != nil {
			return fmt.Errorf("verify Worker credentials: %w", err)
		}
		fmt.Fprintf(a.stdout, "Endpoint: %s\nToken: configured\n", cfg.Endpoint)
		return nil
	default:
		return fmt.Errorf("unknown auth command %q", args[0])
	}
}

func newFlagSet(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
}

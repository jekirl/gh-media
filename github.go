package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

type repository struct {
	NameWithOwner string `json:"nameWithOwner"`
}

type githubIssue struct {
	ID          int64     `json:"id"`
	Body        string    `json:"body"`
	HTMLURL     string    `json:"html_url"`
	PullRequest *struct{} `json:"pull_request,omitempty"`
}

func validateTargetKind(issue githubIssue, kind string) error {
	isPullRequest := issue.PullRequest != nil
	if kind == "pull_request" && !isPullRequest {
		return errors.New("the --pr target is an issue; use --issue instead")
	}
	if kind == "issue" && isPullRequest {
		return errors.New("the --issue target is a pull request; use --pr instead")
	}
	return nil
}

type githubComment struct {
	ID      int64  `json:"id"`
	Body    string `json:"body"`
	HTMLURL string `json:"html_url"`
}

func (a *app) resolveRepository(ctx context.Context, name string) (repository, error) {
	args := []string{"repo", "view"}
	if name != "" {
		args = append(args, name)
	}
	args = append(args, "--json", "nameWithOwner")
	output, err := a.runGH(ctx, nil, args...)
	if err != nil {
		return repository{}, fmt.Errorf("resolve repository: %w", err)
	}
	var repo repository
	if err := json.Unmarshal(output, &repo); err != nil {
		return repo, fmt.Errorf("resolve repository: %w", err)
	}
	if !validRepo(repo.NameWithOwner) {
		return repo, errors.New("resolve repository: GitHub returned an invalid repository name")
	}
	return repo, nil
}

func validRepo(value string) bool {
	parts := strings.Split(value, "/")
	return len(parts) == 2 && parts[0] != "" && parts[1] != "" && !strings.ContainsAny(value, " \t\r\n")
}

func (a *app) createComment(ctx context.Context, repo string, number int, body string) (githubComment, error) {
	payload, err := json.Marshal(map[string]string{"body": body})
	if err != nil {
		return githubComment{}, err
	}
	path := fmt.Sprintf("repos/%s/issues/%d/comments", repo, number)
	output, err := a.runGH(ctx, payload, "api", "--method", "POST", path, "--input", "-")
	if err != nil {
		return githubComment{}, fmt.Errorf("create GitHub comment: %w", err)
	}
	var comment githubComment
	if err := json.Unmarshal(output, &comment); err != nil {
		return comment, fmt.Errorf("decode GitHub comment: %w", err)
	}
	if comment.ID == 0 || comment.HTMLURL == "" {
		return comment, errors.New("create GitHub comment: GitHub returned an incomplete response")
	}
	return comment, nil
}

func (a *app) readComment(ctx context.Context, repo string, id int64) (githubComment, error) {
	path := fmt.Sprintf("repos/%s/issues/comments/%d", repo, id)
	output, err := a.runGH(ctx, nil, "api", path)
	if err != nil {
		return githubComment{}, fmt.Errorf("read GitHub comment: %w", err)
	}
	var comment githubComment
	if err := json.Unmarshal(output, &comment); err != nil {
		return comment, fmt.Errorf("decode GitHub comment: %w", err)
	}
	return comment, nil
}

func (a *app) readIssue(ctx context.Context, repo string, number int) (githubIssue, error) {
	path := fmt.Sprintf("repos/%s/issues/%d", repo, number)
	output, err := a.runGH(ctx, nil, "api", path)
	if err != nil {
		return githubIssue{}, fmt.Errorf("read GitHub issue or PR: %w", err)
	}
	var issue githubIssue
	if err := json.Unmarshal(output, &issue); err != nil {
		return issue, fmt.Errorf("decode GitHub issue or PR: %w", err)
	}
	if issue.ID == 0 || issue.HTMLURL == "" {
		return issue, errors.New("read GitHub issue or PR: GitHub returned an incomplete response")
	}
	return issue, nil
}

func (a *app) updateIssueBody(ctx context.Context, repo string, number int, body string) (githubIssue, error) {
	payload, err := json.Marshal(map[string]string{"body": body})
	if err != nil {
		return githubIssue{}, err
	}
	path := fmt.Sprintf("repos/%s/issues/%d", repo, number)
	output, err := a.runGH(ctx, payload, "api", "--method", "PATCH", path, "--input", "-")
	if err != nil {
		return githubIssue{}, fmt.Errorf("update GitHub issue or PR: %w", err)
	}
	var issue githubIssue
	if err := json.Unmarshal(output, &issue); err != nil {
		return issue, fmt.Errorf("decode GitHub issue or PR: %w", err)
	}
	return issue, nil
}

func appendToSection(body, section, content string) string {
	body = strings.TrimRight(body, "\r\n")
	content = strings.Trim(content, "\r\n")
	if section == "" {
		if body == "" {
			return content
		}
		return body + "\n\n" + content
	}

	heading := "## " + strings.TrimSpace(section)
	lines := strings.Split(body, "\n")
	outsideFences := linesOutsideMarkdownFences(lines)
	for i, line := range lines {
		blockText, isBlock := markdownBlockText(line)
		if !outsideFences[i] || !isBlock || !strings.EqualFold(blockText, heading) {
			continue
		}
		insertAt := len(lines)
		for j := i + 1; j < len(lines); j++ {
			if !outsideFences[j] {
				continue
			}
			blockText, isBlock := markdownBlockText(lines[j])
			if isBlock && (strings.HasPrefix(blockText, "# ") || strings.HasPrefix(blockText, "## ")) {
				insertAt = j
				break
			}
		}
		before := strings.TrimRight(strings.Join(lines[:insertAt], "\n"), "\r\n")
		after := strings.TrimLeft(strings.Join(lines[insertAt:], "\n"), "\r\n")
		updated := before + "\n\n" + content
		if after != "" {
			updated += "\n\n" + after
		}
		return updated
	}
	if body == "" {
		return heading + "\n\n" + content
	}
	return body + "\n\n" + heading + "\n\n" + content
}

type markdownFence struct {
	marker byte
	length int
}

func linesOutsideMarkdownFences(lines []string) []bool {
	outside := make([]bool, len(lines))
	var fence markdownFence
	for i, line := range lines {
		blockText, isBlock := markdownBlockText(line)
		marker, length := markdownFenceRun(blockText)
		if fence.length == 0 {
			if isBlock && length >= 3 {
				fence = markdownFence{marker: marker, length: length}
				continue
			}
			outside[i] = true
			continue
		}
		if isBlock && marker == fence.marker && length >= fence.length && length == len(blockText) {
			fence = markdownFence{}
		}
	}
	return outside
}

func markdownBlockText(line string) (string, bool) {
	indent := 0
	for indent < len(line) {
		switch line[indent] {
		case ' ':
			indent++
			if indent > 3 {
				return "", false
			}
		case '\t':
			return "", false
		default:
			return strings.TrimSpace(line[indent:]), true
		}
	}
	return "", true
}

func markdownFenceRun(line string) (byte, int) {
	if len(line) == 0 || (line[0] != '`' && line[0] != '~') {
		return 0, 0
	}
	marker := line[0]
	length := 1
	for length < len(line) && line[length] == marker {
		length++
	}
	return marker, length
}

func verifyURLs(body string, bundle uploadBundle) error {
	urls := []string{bundle.Asset.URL}
	if bundle.Poster != nil {
		urls = append(urls, bundle.Poster.URL)
	}
	for _, assetURL := range urls {
		if !strings.Contains(body, assetURL) {
			return fmt.Errorf("GitHub readback does not contain uploaded URL %s", assetURL)
		}
	}
	return nil
}

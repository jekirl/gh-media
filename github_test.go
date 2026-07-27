package main

import "testing"

func TestAppendToExistingSection(t *testing.T) {
	body := "Intro\n\n## Screenshots\n\nold\n\n## Notes\n\nend"
	got := appendToSection(body, "Screenshots", "new")
	want := "Intro\n\n## Screenshots\n\nold\n\nnew\n\n## Notes\n\nend"
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestAppendCreatesSection(t *testing.T) {
	got := appendToSection("Intro", "Screenshots", "new")
	want := "Intro\n\n## Screenshots\n\nnew"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestAppendIgnoresHeadingsInsideFencedCode(t *testing.T) {
	body := "Intro\n\n## Screenshots\n\n```text\n# sample output\n```\n\nold\n\n## Notes\n\nend"
	got := appendToSection(body, "Screenshots", "new")
	want := "Intro\n\n## Screenshots\n\n```text\n# sample output\n```\n\nold\n\nnew\n\n## Notes\n\nend"
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestAppendDoesNotTreatFencedHeadingAsSection(t *testing.T) {
	body := "Intro\n\n````md\n## Screenshots\n```\n````"
	got := appendToSection(body, "Screenshots", "new")
	want := body + "\n\n## Screenshots\n\nnew"
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestAppendIgnoresIndentedCodeHeadings(t *testing.T) {
	body := "## Screenshots\n\n    # sample output\n    value\n\nold\n\n## Notes"
	got := appendToSection(body, "Screenshots", "new")
	want := "## Screenshots\n\n    # sample output\n    value\n\nold\n\nnew\n\n## Notes"
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestValidateTargetKind(t *testing.T) {
	pullRequest := githubIssue{PullRequest: &struct{}{}}
	if err := validateTargetKind(pullRequest, "pull_request"); err != nil {
		t.Fatal(err)
	}
	if err := validateTargetKind(pullRequest, "issue"); err == nil {
		t.Fatal("expected pull request passed as issue to be rejected")
	}
	if err := validateTargetKind(githubIssue{}, "pull_request"); err == nil {
		t.Fatal("expected issue passed as pull request to be rejected")
	}
}

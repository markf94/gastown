package refinery

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"

	"github.com/steveyegge/gastown/internal/git"
)

// GitLabMR describes the GitLab merge request fields needed by the refinery.
type GitLabMR struct {
	IID int
	URL string
}

// GitLabMRProvider abstracts GitLab Merge Request operations.
type GitLabMRProvider interface {
	PRProvider
	FindMR(branch string) (GitLabMR, error)
	CreateMR(source, target, title, description string) (GitLabMR, error)
	IsMRApproved(iid int) (bool, error)
	MergeMR(iid int, method string) (string, error)
}

// glabGitLabMRProvider implements GitLabMRProvider using the glab CLI.
type glabGitLabMRProvider struct {
	git *git.Git
}

func newGlabGitLabMRProvider(g *git.Git) GitLabMRProvider {
	return &glabGitLabMRProvider{git: g}
}

func (p *glabGitLabMRProvider) FindPRNumber(branch string) (int, error) {
	mr, err := p.FindMR(branch)
	return mr.IID, err
}

func (p *glabGitLabMRProvider) IsPRApproved(prNumber int) (bool, error) {
	return p.IsMRApproved(prNumber)
}

func (p *glabGitLabMRProvider) MergePR(prNumber int, method string) (string, error) {
	return p.MergeMR(prNumber, method)
}

func (p *glabGitLabMRProvider) FindMR(branch string) (GitLabMR, error) {
	out, err := p.runGlab("mr", "list", "--source-branch", branch, "--output", "json", "--per-page", "1")
	if err != nil {
		return GitLabMR{}, err
	}
	out = bytes.TrimSpace(out)
	if len(out) == 0 || bytes.Equal(out, []byte("[]")) {
		return GitLabMR{}, nil
	}
	var mrs []struct {
		IID    int    `json:"iid"`
		WebURL string `json:"web_url"`
		URL    string `json:"url"`
	}
	if err := json.Unmarshal(out, &mrs); err != nil {
		return GitLabMR{}, fmt.Errorf("parse glab mr list output: %w", err)
	}
	if len(mrs) == 0 {
		return GitLabMR{}, nil
	}
	return GitLabMR{IID: mrs[0].IID, URL: firstNonEmpty(mrs[0].WebURL, mrs[0].URL)}, nil
}

func (p *glabGitLabMRProvider) CreateMR(source, target, title, description string) (GitLabMR, error) {
	_, err := p.runGlab("mr", "create",
		"--source-branch", source,
		"--target-branch", target,
		"--title", title,
		"--description", description,
		"--remove-source-branch=false",
		"--yes",
		"--no-editor",
	)
	if err != nil {
		mr, apiErr := p.createMRViaAPI(source, target, title, description)
		if apiErr != nil {
			return GitLabMR{}, fmt.Errorf("glab mr create failed: %w; API fallback failed: %v", err, apiErr)
		}
		return mr, nil
	}
	mr, findErr := p.FindMR(source)
	if findErr != nil {
		return GitLabMR{}, fmt.Errorf("created MR but failed to look it up: %w", findErr)
	}
	if mr.IID == 0 {
		return GitLabMR{}, fmt.Errorf("created MR but could not find it for source branch %s", source)
	}
	return mr, nil
}

func (p *glabGitLabMRProvider) createMRViaAPI(source, target, title, description string) (GitLabMR, error) {
	out, err := p.runGlab("api", "projects/:fullpath/merge_requests",
		"--method", "POST",
		"--field", "source_branch="+source,
		"--field", "target_branch="+target,
		"--field", "title="+title,
		"--field", "description="+description,
		"--field", "remove_source_branch=false",
	)
	if err != nil {
		return GitLabMR{}, err
	}
	var mr struct {
		IID    int    `json:"iid"`
		WebURL string `json:"web_url"`
		URL    string `json:"url"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), &mr); err != nil {
		return GitLabMR{}, fmt.Errorf("parse GitLab create MR response: %w", err)
	}
	return GitLabMR{IID: mr.IID, URL: firstNonEmpty(mr.WebURL, mr.URL)}, nil
}

func (p *glabGitLabMRProvider) IsMRApproved(iid int) (bool, error) {
	out, err := p.runGlab("api", fmt.Sprintf("projects/:fullpath/merge_requests/%d/approvals", iid))
	if err != nil {
		return false, err
	}
	var approvals struct {
		Approved        bool  `json:"approved"`
		ApprovalsLeft   int   `json:"approvals_left"`
		ApprovalsNeeded int   `json:"approvals_required"`
		ApprovedBy      []any `json:"approved_by"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), &approvals); err != nil {
		return false, fmt.Errorf("parse GitLab approvals response: %w", err)
	}
	if approvals.Approved {
		return true, nil
	}
	if approvals.ApprovalsNeeded > 0 {
		return approvals.ApprovalsLeft == 0, nil
	}
	return len(approvals.ApprovedBy) > 0, nil
}

func (p *glabGitLabMRProvider) MergeMR(iid int, method string) (string, error) {
	args := []string{"mr", "merge", fmt.Sprintf("%d", iid), "--yes", "--remove-source-branch"}
	if method == "squash" {
		args = append(args, "--squash")
	}
	if _, err := p.runGlab(args...); err != nil {
		return "", err
	}
	return "", nil
}

func (p *glabGitLabMRProvider) runGlab(args ...string) ([]byte, error) {
	cmd := exec.Command("glab", args...)
	cmd.Dir = p.git.WorkDir()
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("glab %s failed: %s: %w", strings.Join(args, " "), strings.TrimSpace(string(out)), err)
	}
	return out, nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

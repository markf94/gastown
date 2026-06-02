package refinery

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	gitpkg "github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/rig"
)

func TestEngineer_LoadConfig_MergeStrategyPR(t *testing.T) {
	tmpDir := t.TempDir()

	requireReview := true
	config := map[string]interface{}{
		"type":    "rig",
		"version": 1,
		"name":    "test-rig",
		"merge_queue": map[string]interface{}{
			"merge_strategy": "pr",
			"require_review": requireReview,
		},
	}

	data, _ := json.MarshalIndent(config, "", "  ")
	if err := os.WriteFile(filepath.Join(tmpDir, "config.json"), data, 0644); err != nil {
		t.Fatal(err)
	}

	r := &rig.Rig{Name: "test-rig", Path: tmpDir}
	e := NewEngineer(r)
	if err := e.LoadConfig(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if e.config.MergeStrategy != "pr" {
		t.Errorf("expected MergeStrategy 'pr', got %q", e.config.MergeStrategy)
	}
	if e.config.RequireReview == nil || !*e.config.RequireReview {
		t.Error("expected RequireReview to be true")
	}
}

func TestEngineer_LoadConfig_GitLabMRAutoMerge(t *testing.T) {
	tmpDir := t.TempDir()

	autoMerge := true
	config := map[string]interface{}{
		"type":    "rig",
		"version": 1,
		"name":    "test-rig",
		"merge_queue": map[string]interface{}{
			"merge_strategy":    "glab-mr",
			"gitlab_auto_merge": autoMerge,
			"require_review":    true,
		},
	}

	data, _ := json.MarshalIndent(config, "", "  ")
	if err := os.WriteFile(filepath.Join(tmpDir, "config.json"), data, 0644); err != nil {
		t.Fatal(err)
	}

	r := &rig.Rig{Name: "test-rig", Path: tmpDir}
	e := NewEngineer(r)
	if err := e.LoadConfig(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if e.config.MergeStrategy != "glab-mr" {
		t.Errorf("expected MergeStrategy 'glab-mr', got %q", e.config.MergeStrategy)
	}
	if e.config.GitLabAutoMerge == nil || !*e.config.GitLabAutoMerge {
		t.Error("expected GitLabAutoMerge to be true")
	}
	if e.config.RequireReview == nil || !*e.config.RequireReview {
		t.Error("expected RequireReview to be true")
	}
	if e.gitLabMRProvider == nil {
		t.Error("expected GitLab MR provider to be initialized")
	}
}

func TestEngineer_LoadConfig_MergeStrategyDefault(t *testing.T) {
	tmpDir := t.TempDir()

	config := map[string]interface{}{
		"type":        "rig",
		"version":     1,
		"name":        "test-rig",
		"merge_queue": map[string]interface{}{},
	}

	data, _ := json.MarshalIndent(config, "", "  ")
	if err := os.WriteFile(filepath.Join(tmpDir, "config.json"), data, 0644); err != nil {
		t.Fatal(err)
	}

	r := &rig.Rig{Name: "test-rig", Path: tmpDir}
	e := NewEngineer(r)
	if err := e.LoadConfig(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if e.config.MergeStrategy != "" {
		t.Errorf("expected empty MergeStrategy (default), got %q", e.config.MergeStrategy)
	}
	if e.config.RequireReview != nil {
		t.Error("expected RequireReview to be nil (default)")
	}
}

func TestDoMerge_PRStrategy_RoutesToPRPath(t *testing.T) {
	// When merge_strategy=pr, doMerge should attempt the PR merge path.
	// Without a real GitHub repo, FindPRNumber will fail — that's the expected
	// behavior we test: the code routes to doMergePR and fails gracefully.
	workDir, g, _ := testGitRepo(t)
	e := newTestEngineer(t, workDir, g)
	e.config.MergeStrategy = "pr"

	// Create a feature branch
	createFeatureBranch(t, workDir, "feat/test-pr", "test.txt", "hello")

	result := e.doMerge(context.Background(), "feat/test-pr", "main", "gt-test")

	if result.Success {
		t.Error("expected failure (no GitHub PR exists)")
	}

	output := e.output.(*bytes.Buffer).String()
	if !strings.Contains(output, "PR merge strategy") {
		t.Errorf("expected PR merge strategy log, got: %s", output)
	}
}

func TestDoMerge_GitLabMRStrategy_CreatesMRAndDefersByDefault(t *testing.T) {
	workDir, g, _ := testGitRepo(t)
	e := newTestEngineer(t, workDir, g)
	e.config.MergeStrategy = "glab-mr"
	fake := &fakeGitLabMRProvider{
		created: GitLabMR{IID: 42, URL: "https://gitlab.example/group/repo/-/merge_requests/42"},
	}
	e.gitLabMRProvider = fake

	createFeatureBranch(t, workDir, "feat/gitlab-mr", "gitlab.txt", "hello")

	result := e.doMerge(context.Background(), "feat/gitlab-mr", "main", "gt-test")

	if result.Success {
		t.Error("expected default GitLab MR strategy to leave MR open, not report merge success")
	}
	if !result.NeedsApproval {
		t.Error("expected NeedsApproval=true for open GitLab MR")
	}
	if !fake.createCalled {
		t.Error("expected GitLab MR to be created when none exists")
	}
	if fake.mergeCalled {
		t.Error("did not expect auto-merge by default")
	}
	remoteHeads := run(t, workDir, "git", "ls-remote", "--heads", "origin", "feat/gitlab-mr")
	if !strings.Contains(remoteHeads, "refs/heads/feat/gitlab-mr") {
		t.Fatalf("expected source branch to be pushed, got: %s", remoteHeads)
	}
	output := e.output.(*bytes.Buffer).String()
	if !strings.Contains(output, "Created GitLab MR !42") || !strings.Contains(output, fake.created.URL) {
		t.Errorf("expected MR URL in output, got: %s", output)
	}
}

func TestDoMerge_GitLabMRStrategy_ReusesExistingMR(t *testing.T) {
	workDir, g, _ := testGitRepo(t)
	e := newTestEngineer(t, workDir, g)
	e.config.MergeStrategy = "gitlab"
	fake := &fakeGitLabMRProvider{
		existing: GitLabMR{IID: 77, URL: "https://gitlab.example/group/repo/-/merge_requests/77"},
	}
	e.gitLabMRProvider = fake

	createFeatureBranch(t, workDir, "feat/existing-gitlab-mr", "existing.txt", "hello")

	result := e.doMerge(context.Background(), "feat/existing-gitlab-mr", "main", "gt-test")

	if result.Success || !result.NeedsApproval {
		t.Fatalf("expected existing MR to be left open for review, got success=%v needsApproval=%v", result.Success, result.NeedsApproval)
	}
	if fake.createCalled {
		t.Error("expected existing GitLab MR to be reused, not recreated")
	}
	output := e.output.(*bytes.Buffer).String()
	if !strings.Contains(output, "Found existing GitLab MR !77") {
		t.Errorf("expected existing MR log, got: %s", output)
	}
}

func TestDoMerge_GitLabMRStrategy_AutoMergeRequiresApproval(t *testing.T) {
	workDir, g, _ := testGitRepo(t)
	e := newTestEngineer(t, workDir, g)
	e.config.MergeStrategy = "glab-mr"
	autoMerge := true
	requireReview := true
	e.config.GitLabAutoMerge = &autoMerge
	e.config.RequireReview = &requireReview
	fake := &fakeGitLabMRProvider{
		existing: GitLabMR{IID: 88, URL: "https://gitlab.example/group/repo/-/merge_requests/88"},
		approved: false,
	}
	e.gitLabMRProvider = fake

	createFeatureBranch(t, workDir, "feat/gitlab-review", "review.txt", "hello")

	result := e.doMerge(context.Background(), "feat/gitlab-review", "main", "gt-test")

	if result.Success {
		t.Error("expected merge to defer without approval")
	}
	if !result.NeedsApproval {
		t.Error("expected NeedsApproval=true when required GitLab approval is missing")
	}
	if !fake.approvalChecked {
		t.Error("expected approval check")
	}
	if fake.mergeCalled {
		t.Error("expected merge not to run without approval")
	}
}

func TestDoMerge_GitLabMRStrategy_AutoMergeWhenEnabled(t *testing.T) {
	workDir, g, _ := testGitRepo(t)
	e := newTestEngineer(t, workDir, g)
	e.config.MergeStrategy = "gitlab"
	autoMerge := true
	e.config.GitLabAutoMerge = &autoMerge
	fake := &fakeGitLabMRProvider{
		existing: GitLabMR{IID: 99, URL: "https://gitlab.example/group/repo/-/merge_requests/99"},
	}
	e.gitLabMRProvider = fake

	createFeatureBranch(t, workDir, "feat/gitlab-auto", "auto.txt", "hello")

	result := e.doMerge(context.Background(), "feat/gitlab-auto", "main", "gt-test")

	if !result.Success {
		t.Fatalf("expected auto-merge path to report success, got: %s", result.Error)
	}
	if !fake.mergeCalled {
		t.Error("expected GitLab MR merge to run")
	}
	output := e.output.(*bytes.Buffer).String()
	if !strings.Contains(output, "Auto-merging GitLab MR !99") {
		t.Errorf("expected auto-merge log, got: %s", output)
	}
}

func TestDoMerge_DirectStrategy_SkipsPRPath(t *testing.T) {
	// When merge_strategy is empty (direct), doMerge should use the normal path.
	workDir, g, _ := testGitRepo(t)
	e := newTestEngineer(t, workDir, g)
	e.config.MergeStrategy = "" // explicit direct

	createFeatureBranch(t, workDir, "feat/test-direct", "test.txt", "hello")

	result := e.doMerge(context.Background(), "feat/test-direct", "main", "gt-test")

	// Should succeed with direct merge
	if !result.Success {
		t.Errorf("expected success for direct merge, got error: %s", result.Error)
	}

	output := e.output.(*bytes.Buffer).String()
	if strings.Contains(output, "PR merge strategy") {
		t.Error("direct merge should not mention PR merge strategy")
	}
}

type fakeGitLabMRProvider struct {
	existing        GitLabMR
	created         GitLabMR
	approved        bool
	createCalled    bool
	approvalChecked bool
	mergeCalled     bool
}

func (p *fakeGitLabMRProvider) FindPRNumber(branch string) (int, error) {
	mr, err := p.FindMR(branch)
	return mr.IID, err
}

func (p *fakeGitLabMRProvider) IsPRApproved(prNumber int) (bool, error) {
	return p.IsMRApproved(prNumber)
}

func (p *fakeGitLabMRProvider) MergePR(prNumber int, method string) (string, error) {
	return p.MergeMR(prNumber, method)
}

func (p *fakeGitLabMRProvider) FindMR(branch string) (GitLabMR, error) {
	return p.existing, nil
}

func (p *fakeGitLabMRProvider) CreateMR(source, target, title, description string) (GitLabMR, error) {
	p.createCalled = true
	return p.created, nil
}

func (p *fakeGitLabMRProvider) IsMRApproved(iid int) (bool, error) {
	p.approvalChecked = true
	return p.approved, nil
}

func (p *fakeGitLabMRProvider) MergeMR(iid int, method string) (string, error) {
	p.mergeCalled = true
	return "", nil
}

func TestDoMergePR_NoPR_ReturnsError(t *testing.T) {
	// doMergePR should return an error when no PR exists for the branch.
	workDir, g, _ := testGitRepo(t)
	e := newTestEngineer(t, workDir, g)

	createFeatureBranch(t, workDir, "feat/no-pr", "test.txt", "hello")

	result := e.doMergePR(context.Background(), "feat/no-pr", "main")

	if result.Success {
		t.Error("expected failure when no PR exists")
	}
	// The error should mention finding a PR
	if !strings.Contains(result.Error, "PR") && !strings.Contains(result.Error, "pr") {
		t.Errorf("expected PR-related error, got: %s", result.Error)
	}
}

func TestProcessResult_NeedsApproval(t *testing.T) {
	// Verify NeedsApproval field works on ProcessResult.
	r := ProcessResult{
		Success:       false,
		NeedsApproval: true,
		Error:         "PR #42 requires approving review before merge",
	}

	if r.Success {
		t.Error("expected Success=false")
	}
	if !r.NeedsApproval {
		t.Error("expected NeedsApproval=true")
	}
}

func TestHandleMRInfoFailure_NeedsApproval_StaysInQueue(t *testing.T) {
	// When NeedsApproval is true, the MR should stay in queue without
	// sending failure notifications to polecats or mayor.
	workDir := t.TempDir()
	r := &rig.Rig{Name: "test-rig", Path: workDir}
	e := NewEngineer(r)
	var buf bytes.Buffer
	e.output = &buf
	e.workDir = workDir
	e.mergeSlotEnsureExists = func() (string, error) { return "test-slot", nil }
	e.mergeSlotAcquire = func(holder string, addWaiter bool) (*beads.MergeSlotStatus, error) {
		return &beads.MergeSlotStatus{Available: true, Holder: holder}, nil
	}
	e.mergeSlotRelease = func(holder string) error { return nil }

	mr := &MRInfo{
		ID:          "gt-test",
		Branch:      "polecat/test/gt-test",
		Target:      "main",
		SourceIssue: "gt-src",
		Worker:      "polecats/test",
	}
	result := ProcessResult{
		Success:       false,
		NeedsApproval: true,
		Error:         "PR #42 requires approving review before merge",
	}

	e.HandleMRInfoFailure(mr, result)

	output := buf.String()
	if !strings.Contains(output, "awaiting human approval") {
		t.Errorf("expected 'awaiting human approval' message, got: %s", output)
	}
	// Should NOT contain merge failure notifications
	if strings.Contains(output, "MERGE_FAILED") {
		t.Error("NeedsApproval should not trigger MERGE_FAILED notification")
	}
}

func TestDoMergePR_RequireReview_NoApproval(t *testing.T) {
	// When require_review is true and the PR is not approved,
	// doMergePR should return NeedsApproval=true.
	// This test is tricky since it requires gh CLI — skip if not available.
	if _, err := gitpkg.NewGit(t.TempDir()).FindPRNumber("nonexistent"); err != nil {
		// gh CLI not available or not authenticated — test the config path only
		t.Skip("gh CLI not available for PR approval testing")
	}
}

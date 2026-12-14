package gitship

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strings"
	"time"
)

// ShipRequest describes the verified bundle to turn into a GitHub Pull Request.
type ShipRequest struct {
	RepoURL       string            `json:"repo_url"`
	BaseBranch    string            `json:"base_branch"`
	BranchName    string            `json:"branch_name"`
	Title         string            `json:"title"`
	Body          string            `json:"body"`
	CommitMessage string            `json:"commit_message"`
	Files         map[string]string `json:"files"`
	Draft         bool              `json:"draft,omitempty"`
}

// ShipResult reports the created branch, commit SHA, and PR URL (or dry-run status when token is unset).
type ShipResult struct {
	Owner      string          `json:"owner"`
	Repo       string          `json:"repo"`
	BaseBranch string          `json:"base_branch"`
	Branch     string          `json:"branch"`
	CommitSHA  string          `json:"commit_sha,omitempty"`
	PRNumber   int             `json:"pr_number,omitempty"`
	PRURL      string          `json:"pr_url,omitempty"`
	DryRun     bool            `json:"dry_run,omitempty"`
	Message    string          `json:"message,omitempty"`
	Secrets    []SecretFinding `json:"secrets,omitempty"`
}

// Shipper pushes verified file bundles to GitHub via the Git Data API and opens Pull Requests.
type Shipper struct {
	Token      string
	APIBase    string
	HTTPClient *http.Client
}

// NewShipper constructs a GitHub Shipper. Empty token runs in safe dry-run mode (still running secret scan).
func NewShipper(token string) *Shipper {
	return &Shipper{
		Token:      strings.TrimSpace(token),
		APIBase:    "https://api.github.com",
		HTTPClient: &http.Client{Timeout: 25 * time.Second},
	}
}

// Configured reports whether a GitHub token is present for live PR creation.
func (s *Shipper) Configured() bool {
	return s != nil && strings.TrimSpace(s.Token) != ""
}

// ParseGitHubRepo extracts owner and repo from HTTPS or SSH GitHub URLs.
func ParseGitHubRepo(raw string) (string, string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", fmt.Errorf("repository URL is required")
	}
	if strings.HasPrefix(raw, "git@github.com:") {
		trimmed := strings.TrimPrefix(raw, "git@github.com:")
		trimmed = strings.TrimSuffix(trimmed, ".git")
		parts := strings.Split(strings.Trim(trimmed, "/"), "/")
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return "", "", fmt.Errorf("invalid github SSH URL %q", raw)
		}
		return parts[0], parts[1], nil
	}
	if !strings.Contains(raw, "://") && strings.Count(raw, "/") == 1 {
		parts := strings.Split(strings.TrimSuffix(raw, ".git"), "/")
		if parts[0] != "" && parts[1] != "" {
			return parts[0], parts[1], nil
		}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", fmt.Errorf("parse repo URL: %w", err)
	}
	if !strings.EqualFold(u.Hostname(), "github.com") {
		return "", "", fmt.Errorf("unsupported git host %q (only github.com PR shipping is supported)", u.Hostname())
	}
	cleaned := strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git")
	parts := strings.Split(cleaned, "/")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return "", "", fmt.Errorf("invalid github repo URL %q", raw)
	}
	return parts[0], parts[1], nil
}

// Ship scans files for secrets, creates a commit on a new branch via GitHub Git Data API, and opens a PR.
func (s *Shipper) Ship(ctx context.Context, req ShipRequest) (*ShipResult, error) {
	if len(req.Files) == 0 {
		return nil, fmt.Errorf("no files to ship")
	}
	findings := ScanFiles(req.Files)
	if len(findings) > 0 {
		return &ShipResult{
			Secrets: findings,
			Message: "blocked by pre-PR secret scan: " + FormatFindings(findings),
		}, fmt.Errorf("pre-PR secret scan blocked shipping (%d finding(s)): %s", len(findings), FormatFindings(findings))
	}

	owner, repo, err := ParseGitHubRepo(req.RepoURL)
	if err != nil {
		return nil, err
	}
	baseBranch := strings.TrimSpace(req.BaseBranch)
	if baseBranch == "" {
		baseBranch = "main"
	}
	branch := sanitizeBranch(req.BranchName)
	if branch == "" {
		branch = fmt.Sprintf("pantheon/ship-%d", time.Now().UTC().Unix())
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = "Pantheon verified build"
	}
	commitMsg := strings.TrimSpace(req.CommitMessage)
	if commitMsg == "" {
		commitMsg = title
	}

	res := &ShipResult{
		Owner:      owner,
		Repo:       repo,
		BaseBranch: baseBranch,
		Branch:     branch,
	}

	if !s.Configured() {
		res.DryRun = true
		res.Message = fmt.Sprintf("Pre-PR secret scan passed (%d files). Set PANTHEON_GITHUB_TOKEN to open PR on %s/%s (%s -> %s).", len(req.Files), owner, repo, branch, baseBranch)
		return res, nil
	}

	// 1. Resolve base branch head SHA.
	var refResp struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := s.doJSON(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/%s/git/ref/heads/%s", owner, repo, url.PathEscape(baseBranch)), nil, &refResp); err != nil {
		return nil, fmt.Errorf("resolve base branch %s: %w", baseBranch, err)
	}
	baseSHA := refResp.Object.SHA
	if baseSHA == "" {
		return nil, fmt.Errorf("empty SHA for base branch %s", baseBranch)
	}

	// 2. Resolve base commit's tree SHA.
	var baseCommit struct {
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
	}
	if err := s.doJSON(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/%s/git/commits/%s", owner, repo, baseSHA), nil, &baseCommit); err != nil {
		return nil, fmt.Errorf("fetch base commit: %w", err)
	}

	// 3. Create blobs and tree entries in deterministic path order.
	paths := make([]string, 0, len(req.Files))
	for p := range req.Files {
		clean := path.Clean(strings.TrimPrefix(strings.TrimSpace(p), "/"))
		if clean == "." || clean == "" || strings.HasPrefix(clean, "..") {
			continue
		}
		paths = append(paths, clean)
	}
	sort.Strings(paths)
	if len(paths) == 0 {
		return nil, fmt.Errorf("no valid relative file paths to ship")
	}

	type treeEntry struct {
		Path string `json:"path"`
		Mode string `json:"mode"`
		Type string `json:"type"`
		SHA  string `json:"sha"`
	}
	entries := make([]treeEntry, 0, len(paths))
	for _, p := range paths {
		var blobResp struct {
			SHA string `json:"sha"`
		}
		content := req.Files[p]
		if err := s.doJSON(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/%s/git/blobs", owner, repo), map[string]any{
			"content":  base64.StdEncoding.EncodeToString([]byte(content)),
			"encoding": "base64",
		}, &blobResp); err != nil {
			return nil, fmt.Errorf("create blob for %s: %w", p, err)
		}
		entries = append(entries, treeEntry{
			Path: p,
			Mode: "100644",
			Type: "blob",
			SHA:  blobResp.SHA,
		})
	}

	// 4. Create new tree layered on base tree.
	var treeResp struct {
		SHA string `json:"sha"`
	}
	if err := s.doJSON(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/%s/git/trees", owner, repo), map[string]any{
		"base_tree": baseCommit.Tree.SHA,
		"tree":      entries,
	}, &treeResp); err != nil {
		return nil, fmt.Errorf("create git tree: %w", err)
	}

	// 5. Create commit.
	var commitResp struct {
		SHA string `json:"sha"`
	}
	if err := s.doJSON(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/%s/git/commits", owner, repo), map[string]any{
		"message": commitMsg,
		"tree":    treeResp.SHA,
		"parents": []string{baseSHA},
	}, &commitResp); err != nil {
		return nil, fmt.Errorf("create commit: %w", err)
	}
	res.CommitSHA = commitResp.SHA

	// 6. Create branch ref (or update if it already exists from a retry).
	if err := s.doJSON(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/%s/git/refs", owner, repo), map[string]any{
		"ref": "refs/heads/" + branch,
		"sha": commitResp.SHA,
	}, nil); err != nil {
		if uerr := s.doJSON(ctx, http.MethodPatch, fmt.Sprintf("/repos/%s/%s/git/refs/heads/%s", owner, repo, url.PathEscape(branch)), map[string]any{
			"sha":   commitResp.SHA,
			"force": false,
		}, nil); uerr != nil {
			return nil, fmt.Errorf("create branch %s: %w", branch, err)
		}
	}

	// 7. Open Pull Request.
	var prResp struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
	}
	if err := s.doJSON(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/%s/pulls", owner, repo), map[string]any{
		"title": title,
		"head":  branch,
		"base":  baseBranch,
		"body":  req.Body,
		"draft": req.Draft,
	}, &prResp); err != nil {
		return nil, fmt.Errorf("create pull request: %w", err)
	}
	res.PRNumber = prResp.Number
	res.PRURL = prResp.HTMLURL
	res.Message = fmt.Sprintf("Opened PR #%d on %s/%s", prResp.Number, owner, repo)
	return res, nil
}

func (s *Shipper) doJSON(ctx context.Context, method, endpoint string, body any, out any) error {
	base := strings.TrimRight(s.APIBase, "/")
	if base == "" {
		base = "https://api.github.com"
	}
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+endpoint, rdr)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+s.Token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "pantheon-gitship")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := s.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 25 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("github %s %s returned HTTP %d: %s", method, endpoint, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decode github response: %w", err)
		}
	}
	return nil
}

func sanitizeBranch(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '/' || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "/-.")
	out = strings.ReplaceAll(out, "..", "-")
	if len(out) > 80 {
		out = strings.TrimRight(out[:80], "/-.")
	}
	return out
}

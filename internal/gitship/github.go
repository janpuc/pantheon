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

// ShipRequest describes the verified bundle to turn into a Pull Request.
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

// Shipper pushes verified file bundles to GitHub, GitHub Enterprise, Forgejo, or Gitea and opens Pull Requests.
type Shipper struct {
	Token      string
	Provider   string // github (default) | gitea | forgejo
	Host       string // e.g. github.com, git.example.com
	APIBase    string
	HTTPClient *http.Client
}

// NewShipper constructs a GitHub Shipper. Empty token runs in safe dry-run mode (still running secret scan).
func NewShipper(token string) *Shipper {
	return NewShipperWithConfig(token, "github", "github.com", "https://api.github.com")
}

// NewShipperWithConfig constructs a forge-configurable Shipper (github, gitea, or forgejo).
func NewShipperWithConfig(token, provider, host, apiBase string) *Shipper {
	prov := strings.ToLower(strings.TrimSpace(provider))
	if prov == "" {
		prov = "github"
	}
	h := strings.TrimSpace(host)
	if h == "" && prov == "github" {
		h = "github.com"
	}
	base := strings.TrimRight(strings.TrimSpace(apiBase), "/")
	if base == "" {
		switch prov {
		case "gitea", "forgejo":
			if h != "" {
				base = "https://" + h + "/api/v1"
			}
		default:
			if h != "" && !strings.EqualFold(h, "github.com") {
				base = "https://" + h + "/api/v3"
			} else {
				base = "https://api.github.com"
			}
		}
	}
	return &Shipper{
		Token:      strings.TrimSpace(token),
		Provider:   prov,
		Host:       h,
		APIBase:    base,
		HTTPClient: &http.Client{Timeout: 25 * time.Second},
	}
}

// Configured reports whether a forge API token is present for live PR creation.
func (s *Shipper) Configured() bool {
	return s != nil && strings.TrimSpace(s.Token) != ""
}

func (s *Shipper) providerName() string {
	if s == nil || strings.TrimSpace(s.Provider) == "" {
		return "github"
	}
	return strings.ToLower(strings.TrimSpace(s.Provider))
}

// ParseGitHubRepo extracts owner and repo from HTTPS or SSH GitHub URLs.
func ParseGitHubRepo(raw string) (string, string, error) {
	owner, repo, _, err := ParseRepoURL(raw, "github.com")
	return owner, repo, err
}

// ParseRepoURL extracts owner, repo, and host from HTTPS, SSH, or owner/repo shorthand.
// When expectedHost is non-empty, mismatched hosts are rejected.
func ParseRepoURL(raw, expectedHost string) (owner, repo, host string, err error) {
	raw = strings.TrimSpace(raw)
	expectedHost = strings.TrimSpace(expectedHost)
	if raw == "" {
		return "", "", "", fmt.Errorf("repository URL is required")
	}
	// SCP-style SSH URL: git@host:owner/repo(.git)
	if strings.HasPrefix(raw, "git@") && strings.Contains(raw, ":") {
		rest := strings.TrimPrefix(raw, "git@")
		h, p, ok := strings.Cut(rest, ":")
		if !ok || strings.TrimSpace(h) == "" {
			return "", "", "", fmt.Errorf("invalid SSH repo URL %q", raw)
		}
		if expectedHost != "" && !strings.EqualFold(h, expectedHost) {
			return "", "", "", fmt.Errorf("unsupported git host %q (configured host is %q)", h, expectedHost)
		}
		trimmed := strings.TrimSuffix(strings.Trim(p, "/"), ".git")
		parts := strings.Split(trimmed, "/")
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return "", "", "", fmt.Errorf("invalid SSH repo URL %q", raw)
		}
		return parts[0], parts[1], h, nil
	}
	// owner/repo shorthand
	if !strings.Contains(raw, "://") && strings.Count(raw, "/") == 1 {
		parts := strings.Split(strings.TrimSuffix(raw, ".git"), "/")
		if parts[0] != "" && parts[1] != "" {
			return parts[0], parts[1], expectedHost, nil
		}
	}
	u, perr := url.Parse(raw)
	if perr != nil {
		return "", "", "", fmt.Errorf("parse repo URL: %w", perr)
	}
	if u.Hostname() == "" {
		return "", "", "", fmt.Errorf("invalid repo URL %q", raw)
	}
	if expectedHost != "" && !strings.EqualFold(u.Hostname(), expectedHost) {
		return "", "", "", fmt.Errorf("unsupported git host %q (configured host is %q)", u.Hostname(), expectedHost)
	}
	cleaned := strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git")
	parts := strings.Split(cleaned, "/")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return "", "", "", fmt.Errorf("invalid repo URL %q", raw)
	}
	return parts[0], parts[1], u.Hostname(), nil
}

// Ship scans files for secrets, creates a commit on a new branch via the configured forge API, and opens a PR.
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

	expectedHost := strings.TrimSpace(s.Host)
	if expectedHost == "" && s.providerName() == "github" {
		expectedHost = "github.com"
	}
	owner, repo, parsedHost, err := ParseRepoURL(req.RepoURL, expectedHost)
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
		res.Message = fmt.Sprintf("Pre-PR secret scan passed (%d files). Configure git.tokenSecretRef to open PR on %s/%s (%s -> %s).", len(req.Files), owner, repo, branch, baseBranch)
		return res, nil
	}

	cleanFiles := make(map[string]string, len(req.Files))
	paths := make([]string, 0, len(req.Files))
	for p, content := range req.Files {
		clean := path.Clean(strings.TrimPrefix(strings.TrimSpace(p), "/"))
		if clean == "." || clean == "" || strings.HasPrefix(clean, "..") {
			continue
		}
		if _, exists := cleanFiles[clean]; !exists {
			paths = append(paths, clean)
		}
		cleanFiles[clean] = content
	}
	sort.Strings(paths)
	if len(paths) == 0 {
		return nil, fmt.Errorf("no valid relative file paths to ship")
	}

	apiBase := s.resolveAPIBase(parsedHost, req.RepoURL)
	switch s.providerName() {
	case "gitea", "forgejo":
		return s.shipGitea(ctx, apiBase, owner, repo, baseBranch, branch, title, commitMsg, req, cleanFiles, paths, res)
	default:
		return s.shipGitHub(ctx, apiBase, owner, repo, baseBranch, branch, title, commitMsg, req, cleanFiles, paths, res)
	}
}

func (s *Shipper) resolveAPIBase(parsedHost, repoURL string) string {
	if base := strings.TrimRight(strings.TrimSpace(s.APIBase), "/"); base != "" {
		return base
	}
	host := parsedHost
	if host == "" {
		host = strings.TrimSpace(s.Host)
	}
	scheme := "https"
	if u, err := url.Parse(repoURL); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
		scheme = u.Scheme
		if u.Host != "" {
			host = u.Host
		}
	}
	switch s.providerName() {
	case "gitea", "forgejo":
		if host != "" {
			return fmt.Sprintf("%s://%s/api/v1", scheme, host)
		}
	default:
		if host != "" && !strings.EqualFold(host, "github.com") {
			return fmt.Sprintf("%s://%s/api/v3", scheme, host)
		}
	}
	return "https://api.github.com"
}

func (s *Shipper) shipGitHub(ctx context.Context, apiBase, owner, repo, baseBranch, branch, title, commitMsg string, req ShipRequest, cleanFiles map[string]string, paths []string, res *ShipResult) (*ShipResult, error) {
	// 1. Resolve base branch head SHA.
	var refResp struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := s.doJSON(ctx, apiBase, http.MethodGet, fmt.Sprintf("/repos/%s/%s/git/ref/heads/%s", owner, repo, escapeRepoFilePath(baseBranch)), nil, &refResp); err != nil {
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
	if err := s.doJSON(ctx, apiBase, http.MethodGet, fmt.Sprintf("/repos/%s/%s/git/commits/%s", owner, repo, baseSHA), nil, &baseCommit); err != nil {
		return nil, fmt.Errorf("fetch base commit: %w", err)
	}

	// 3. Create blobs and tree entries in deterministic path order.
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
		content := cleanFiles[p]
		if err := s.doJSON(ctx, apiBase, http.MethodPost, fmt.Sprintf("/repos/%s/%s/git/blobs", owner, repo), map[string]any{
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
	if err := s.doJSON(ctx, apiBase, http.MethodPost, fmt.Sprintf("/repos/%s/%s/git/trees", owner, repo), map[string]any{
		"base_tree": baseCommit.Tree.SHA,
		"tree":      entries,
	}, &treeResp); err != nil {
		return nil, fmt.Errorf("create git tree: %w", err)
	}

	// 5. Create commit.
	var commitResp struct {
		SHA string `json:"sha"`
	}
	if err := s.doJSON(ctx, apiBase, http.MethodPost, fmt.Sprintf("/repos/%s/%s/git/commits", owner, repo), map[string]any{
		"message": commitMsg,
		"tree":    treeResp.SHA,
		"parents": []string{baseSHA},
	}, &commitResp); err != nil {
		return nil, fmt.Errorf("create commit: %w", err)
	}
	res.CommitSHA = commitResp.SHA

	// 6. Create branch ref (or update if it already exists from a retry).
	if err := s.doJSON(ctx, apiBase, http.MethodPost, fmt.Sprintf("/repos/%s/%s/git/refs", owner, repo), map[string]any{
		"ref": "refs/heads/" + branch,
		"sha": commitResp.SHA,
	}, nil); err != nil {
		if uerr := s.doJSON(ctx, apiBase, http.MethodPatch, fmt.Sprintf("/repos/%s/%s/git/refs/heads/%s", owner, repo, escapeRepoFilePath(branch)), map[string]any{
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
	if err := s.doJSON(ctx, apiBase, http.MethodPost, fmt.Sprintf("/repos/%s/%s/pulls", owner, repo), map[string]any{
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

func (s *Shipper) shipGitea(ctx context.Context, apiBase, owner, repo, baseBranch, branch, title, commitMsg string, req ShipRequest, cleanFiles map[string]string, paths []string, res *ShipResult) (*ShipResult, error) {
	// 1. Create target branch from baseBranch (allow 409 Conflict if branch already exists on retry).
	if err := s.doJSON(ctx, apiBase, http.MethodPost, fmt.Sprintf("/repos/%s/%s/branches", owner, repo), map[string]any{
		"new_branch_name": branch,
		"old_branch_name": baseBranch,
	}, nil); err != nil && !strings.Contains(err.Error(), "HTTP 409") {
		return nil, fmt.Errorf("create branch %s: %w", branch, err)
	}

	// 2. Upsert each file onto the new branch via the Contents API.
	for _, p := range paths {
		escapedPath := escapeRepoFilePath(p)
		var existing struct {
			SHA string `json:"sha"`
		}
		method := http.MethodPost
		payload := map[string]any{
			"branch":  branch,
			"content": base64.StdEncoding.EncodeToString([]byte(cleanFiles[p])),
			"message": commitMsg,
		}
		if err := s.doJSON(ctx, apiBase, http.MethodGet, fmt.Sprintf("/repos/%s/%s/contents/%s?ref=%s", owner, repo, escapedPath, url.QueryEscape(branch)), nil, &existing); err == nil && existing.SHA != "" {
			method = http.MethodPut
			payload["sha"] = existing.SHA
		}
		var writeResp struct {
			Commit struct {
				SHA string `json:"sha"`
			} `json:"commit"`
		}
		if err := s.doJSON(ctx, apiBase, method, fmt.Sprintf("/repos/%s/%s/contents/%s", owner, repo, escapedPath), payload, &writeResp); err != nil {
			return nil, fmt.Errorf("commit file %s: %w", p, err)
		}
		if writeResp.Commit.SHA != "" {
			res.CommitSHA = writeResp.Commit.SHA
		}
	}

	// 3. Open Pull Request.
	var prResp struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
	}
	prTitle := title
	if req.Draft && !strings.HasPrefix(strings.ToUpper(prTitle), "WIP:") {
		prTitle = "WIP: " + prTitle
	}
	if err := s.doJSON(ctx, apiBase, http.MethodPost, fmt.Sprintf("/repos/%s/%s/pulls", owner, repo), map[string]any{
		"title": prTitle,
		"head":  branch,
		"base":  baseBranch,
		"body":  req.Body,
	}, &prResp); err != nil {
		return nil, fmt.Errorf("create pull request: %w", err)
	}
	res.PRNumber = prResp.Number
	res.PRURL = prResp.HTMLURL
	res.Message = fmt.Sprintf("Opened PR #%d on %s/%s", prResp.Number, owner, repo)
	return res, nil
}

func escapeRepoFilePath(p string) string {
	segs := strings.Split(p, "/")
	for i, seg := range segs {
		segs[i] = url.PathEscape(seg)
	}
	return strings.Join(segs, "/")
}

// ForgeError represents a structured GitHub/Gitea/Forgejo API error with actionable user copy.
type ForgeError struct {
	StatusCode int
	Code       string
	Summary    string
	Detail     string
	Retryable  bool
}

func (e *ForgeError) Error() string {
	if e == nil {
		return ""
	}
	if e.Summary != "" {
		return e.Summary
	}
	return e.Detail
}

func classifyForgeHTTPStatus(provider string, statusCode int, endpoint, rawBody string) *ForgeError {
	forgeLabel := "GitHub"
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "gitea":
		forgeLabel = "Gitea"
	case "forgejo":
		forgeLabel = "Forgejo"
	}
	detail := strings.TrimSpace(rawBody)
	lower := strings.ToLower(detail)
	switch statusCode {
	case http.StatusUnauthorized:
		return &ForgeError{
			StatusCode: statusCode,
			Code:       "forge_auth_failed",
			Summary:    forgeLabel + " token invalid or expired",
			Detail:     detail,
			Retryable:  false,
		}
	case http.StatusForbidden:
		if strings.Contains(lower, "rate limit") || strings.Contains(lower, "secondary rate") {
			return &ForgeError{
				StatusCode: http.StatusTooManyRequests,
				Code:       "forge_rate_limited",
				Summary:    forgeLabel + " API rate-limited",
				Detail:     detail,
				Retryable:  true,
			}
		}
		return &ForgeError{
			StatusCode: statusCode,
			Code:       "forge_forbidden",
			Summary:    forgeLabel + " token lacks repository access",
			Detail:     detail,
			Retryable:  false,
		}
	case http.StatusNotFound:
		return &ForgeError{
			StatusCode: statusCode,
			Code:       "forge_not_found",
			Summary:    "Repository not found or missing access",
			Detail:     detail,
			Retryable:  false,
		}
	case http.StatusConflict:
		return &ForgeError{
			StatusCode: statusCode,
			Code:       "forge_conflict",
			Summary:    "Branch already exists",
			Detail:     detail,
			Retryable:  false,
		}
	case http.StatusUnprocessableEntity:
		summary := "Forge rejected branch or pull request"
		if strings.Contains(lower, "already exists") || strings.Contains(lower, "reference already exists") {
			summary = "Branch already exists"
		}
		return &ForgeError{
			StatusCode: statusCode,
			Code:       "forge_unprocessable",
			Summary:    summary,
			Detail:     detail,
			Retryable:  false,
		}
	case http.StatusTooManyRequests:
		return &ForgeError{
			StatusCode: statusCode,
			Code:       "forge_rate_limited",
			Summary:    forgeLabel + " API rate-limited",
			Detail:     detail,
			Retryable:  true,
		}
	default:
		retryable := statusCode >= 500
		summary := fmt.Sprintf("%s API error (HTTP %d)", forgeLabel, statusCode)
		if retryable {
			summary = forgeLabel + " temporarily unavailable"
		}
		return &ForgeError{
			StatusCode: statusCode,
			Code:       "forge_error",
			Summary:    summary,
			Detail:     fmt.Sprintf("%s %s: %s", endpoint, http.StatusText(statusCode), detail),
			Retryable:  retryable,
		}
	}
}

func (s *Shipper) doJSON(ctx context.Context, base, method, endpoint string, body any, out any) error {
	base = strings.TrimRight(base, "/")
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
	prov := s.providerName()
	if prov == "gitea" || prov == "forgejo" {
		req.Header.Set("Authorization", "token "+s.Token)
		req.Header.Set("Accept", "application/json")
	} else {
		req.Header.Set("Authorization", "Bearer "+s.Token)
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	}
	req.Header.Set("User-Agent", "pantheon-gitship")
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
		return classifyForgeHTTPStatus(prov, resp.StatusCode, endpoint, string(raw))
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decode %s response: %w", prov, err)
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
	for {
		next := strings.ReplaceAll(out, "..", "-")
		next = strings.ReplaceAll(next, "//", "/")
		next = strings.Trim(next, "/-.")
		if next == out {
			break
		}
		out = next
	}
	if len(out) > 80 {
		out = strings.TrimRight(out[:80], "/-.")
	}
	return out
}

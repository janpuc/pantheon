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

	"github.com/janpuc/pantheon/internal/httpclient"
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
	Token, Provider, Host, APIBase string
	HTTPClient                     *http.Client
}

func NewShipper(token string) *Shipper {
	return NewShipperWithConfig(token, "github", "github.com", "https://api.github.com")
}

func NewShipperWithConfig(token, provider, host, apiBase string) *Shipper {
	prov := firstNonEmpty(strings.ToLower(provider), "github")
	h := strings.TrimSpace(host)
	if h == "" && prov == "github" {
		h = "github.com"
	}
	base := firstNonEmpty(strings.TrimRight(strings.TrimSpace(apiBase), "/"), defaultAPIBase(prov, "https", h))
	return &Shipper{Token: strings.TrimSpace(token), Provider: prov, Host: h, APIBase: base, HTTPClient: httpclient.New(25 * time.Second)}
}

func defaultAPIBase(prov, scheme, host string) string {
	if host != "" {
		if prov == "gitea" || prov == "forgejo" {
			return fmt.Sprintf("%s://%s/api/v1", scheme, host)
		}
		if !strings.EqualFold(host, "github.com") {
			return fmt.Sprintf("%s://%s/api/v3", scheme, host)
		}
	}
	return "https://api.github.com"
}

func (s *Shipper) Configured() bool { return s != nil && strings.TrimSpace(s.Token) != "" }

func (s *Shipper) providerName() string {
	if s == nil {
		return "github"
	}
	return firstNonEmpty(strings.ToLower(s.Provider), "github")
}

// ParseRepoURL extracts owner, repo, and host from HTTPS, SSH, or owner/repo shorthand.
func ParseRepoURL(raw, expectedHost string) (owner, repo, host string, err error) {
	raw, expectedHost = strings.TrimSpace(raw), strings.TrimSpace(expectedHost)
	if raw == "" {
		return "", "", "", fmt.Errorf("repository URL is required")
	}
	var repoPath string
	switch {
	case strings.HasPrefix(raw, "git@") && strings.Contains(raw, ":"):
		h, p, ok := strings.Cut(strings.TrimPrefix(raw, "git@"), ":")
		if !ok || strings.TrimSpace(h) == "" {
			return "", "", "", fmt.Errorf("invalid SSH repo URL %q", raw)
		}
		host, repoPath = h, p
	case !strings.Contains(raw, "://") && strings.Count(raw, "/") == 1:
		host, repoPath = expectedHost, raw
	default:
		u, perr := url.Parse(raw)
		if perr != nil {
			return "", "", "", fmt.Errorf("parse repo URL: %w", perr)
		}
		if u.Hostname() == "" {
			return "", "", "", fmt.Errorf("invalid repo URL %q", raw)
		}
		host, repoPath = u.Hostname(), u.Path
	}
	if expectedHost != "" && !strings.EqualFold(host, expectedHost) {
		return "", "", "", fmt.Errorf("unsupported git host %q (configured host is %q)", host, expectedHost)
	}
	parts := strings.Split(strings.TrimSuffix(strings.Trim(repoPath, "/"), ".git"), "/")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return "", "", "", fmt.Errorf("invalid repo URL %q", raw)
	}
	return parts[0], parts[1], host, nil
}

// Ship scans files for secrets, creates a commit on a new branch via the configured forge API, and opens a PR.
func (s *Shipper) Ship(ctx context.Context, req ShipRequest) (*ShipResult, error) {
	if len(req.Files) == 0 {
		return nil, fmt.Errorf("no files to ship")
	}
	if findings := ScanFiles(req.Files); len(findings) > 0 {
		msg := FormatFindings(findings)
		return &ShipResult{Secrets: findings, Message: "The secret scan blocked external review: " + msg}, fmt.Errorf("the secret scan blocked external review (%d findings): %s", len(findings), msg)
	}
	expectedHost := strings.TrimSpace(s.Host)
	if expectedHost == "" && s.providerName() == "github" {
		expectedHost = "github.com"
	}
	owner, repo, parsedHost, err := ParseRepoURL(req.RepoURL, expectedHost)
	if err != nil {
		return nil, err
	}
	baseBranch := firstNonEmpty(req.BaseBranch, "main")
	branch := firstNonEmpty(sanitizeBranch(req.BranchName), fmt.Sprintf("pantheon/ship-%d", time.Now().UTC().Unix()))
	title := firstNonEmpty(req.Title, "Pantheon verified build")
	commitMsg := firstNonEmpty(req.CommitMessage, title)

	res := &ShipResult{Owner: owner, Repo: repo, BaseBranch: baseBranch, Branch: branch}
	if !s.Configured() {
		res.DryRun, res.Message = true, fmt.Sprintf("The secret scan passed for %d files. Configure git.tokenSecretRef to request external review on %s/%s (%s to %s).", len(req.Files), owner, repo, branch, baseBranch)
		return res, nil
	}
	cleanFiles, paths := make(map[string]string, len(req.Files)), make([]string, 0, len(req.Files))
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

	apiBase, repoPrefix := s.resolveAPIBase(parsedHost, req.RepoURL), fmt.Sprintf("/repos/%s/%s", owner, repo)
	if prov := s.providerName(); prov == "gitea" || prov == "forgejo" {
		err = s.commitGitea(ctx, apiBase, repoPrefix, baseBranch, branch, commitMsg, cleanFiles, paths, res)
	} else {
		err = s.commitGitHub(ctx, apiBase, repoPrefix, baseBranch, branch, commitMsg, cleanFiles, paths, res)
	}
	if err != nil {
		return nil, err
	}
	return s.openPR(ctx, apiBase, repoPrefix, owner, repo, baseBranch, branch, title, req.Body, req.Draft, res)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func (s *Shipper) resolveAPIBase(parsedHost, repoURL string) string {
	if base := strings.TrimRight(strings.TrimSpace(s.APIBase), "/"); base != "" {
		return base
	}
	host, scheme := firstNonEmpty(parsedHost, s.Host), "https"
	if u, err := url.Parse(repoURL); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
		scheme = u.Scheme
		if u.Host != "" {
			host = u.Host
		}
	}
	return defaultAPIBase(s.providerName(), scheme, host)
}

type shaResp struct {
	SHA string `json:"sha"`
}

func (s *Shipper) openPR(ctx context.Context, apiBase, repoPrefix, owner, repo, baseBranch, branch, title, body string, draft bool, res *ShipResult) (*ShipResult, error) {
	payload := map[string]any{"title": title, "head": branch, "base": baseBranch, "body": body}
	if prov := s.providerName(); prov == "gitea" || prov == "forgejo" {
		if draft && !strings.HasPrefix(strings.ToUpper(title), "WIP:") {
			payload["title"] = "WIP: " + title
		}
	} else {
		payload["draft"] = draft
	}
	var prResp struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
	}
	if err := s.doJSON(ctx, apiBase, http.MethodPost, repoPrefix+"/pulls", payload, &prResp); err != nil {
		return nil, fmt.Errorf("request external review: %w", err)
	}
	res.PRNumber, res.PRURL, res.Message = prResp.Number, prResp.HTMLURL, fmt.Sprintf("Opened external review #%d on %s/%s.", prResp.Number, owner, repo)
	return res, nil
}

func (s *Shipper) commitGitHub(ctx context.Context, apiBase, repoPrefix, baseBranch, branch, commitMsg string, cleanFiles map[string]string, paths []string, res *ShipResult) error {
	var refResp struct {
		Object shaResp `json:"object"`
	}
	if err := s.doJSON(ctx, apiBase, http.MethodGet, repoPrefix+"/git/ref/heads/"+escapeRepoFilePath(baseBranch), nil, &refResp); err != nil {
		return fmt.Errorf("resolve base branch %s: %w", baseBranch, err)
	}
	baseSHA := refResp.Object.SHA
	if baseSHA == "" {
		return fmt.Errorf("empty SHA for base branch %s", baseBranch)
	}
	var baseCommit struct {
		Tree shaResp `json:"tree"`
	}
	if err := s.doJSON(ctx, apiBase, http.MethodGet, repoPrefix+"/git/commits/"+baseSHA, nil, &baseCommit); err != nil {
		return fmt.Errorf("fetch base commit: %w", err)
	}

	type treeEntry struct {
		Path string `json:"path"`
		Mode string `json:"mode"`
		Type string `json:"type"`
		SHA  string `json:"sha"`
	}
	entries := make([]treeEntry, 0, len(paths))
	for _, p := range paths {
		var blob shaResp
		if err := s.doJSON(ctx, apiBase, http.MethodPost, repoPrefix+"/git/blobs", map[string]any{"content": base64.StdEncoding.EncodeToString([]byte(cleanFiles[p])), "encoding": "base64"}, &blob); err != nil {
			return fmt.Errorf("create blob for %s: %w", p, err)
		}
		entries = append(entries, treeEntry{Path: p, Mode: "100644", Type: "blob", SHA: blob.SHA})
	}
	var treeResp, commitResp shaResp
	if err := s.doJSON(ctx, apiBase, http.MethodPost, repoPrefix+"/git/trees", map[string]any{"base_tree": baseCommit.Tree.SHA, "tree": entries}, &treeResp); err != nil {
		return fmt.Errorf("create git tree: %w", err)
	}
	if err := s.doJSON(ctx, apiBase, http.MethodPost, repoPrefix+"/git/commits", map[string]any{"message": commitMsg, "tree": treeResp.SHA, "parents": []string{baseSHA}}, &commitResp); err != nil {
		return fmt.Errorf("create commit: %w", err)
	}
	res.CommitSHA = commitResp.SHA
	if err := s.doJSON(ctx, apiBase, http.MethodPost, repoPrefix+"/git/refs", map[string]any{"ref": "refs/heads/" + branch, "sha": commitResp.SHA}, nil); err != nil {
		if uerr := s.doJSON(ctx, apiBase, http.MethodPatch, repoPrefix+"/git/refs/heads/"+escapeRepoFilePath(branch), map[string]any{"sha": commitResp.SHA, "force": false}, nil); uerr != nil {
			return fmt.Errorf("create branch %s: %w", branch, err)
		}
	}
	return nil
}

func (s *Shipper) commitGitea(ctx context.Context, apiBase, repoPrefix, baseBranch, branch, commitMsg string, cleanFiles map[string]string, paths []string, res *ShipResult) error {
	if err := s.doJSON(ctx, apiBase, http.MethodPost, repoPrefix+"/branches", map[string]any{"new_branch_name": branch, "old_branch_name": baseBranch}, nil); err != nil && !strings.Contains(err.Error(), "HTTP 409") {
		return fmt.Errorf("create branch %s: %w", branch, err)
	}
	for _, p := range paths {
		escapedPath, method := escapeRepoFilePath(p), http.MethodPost
		payload := map[string]any{"branch": branch, "content": base64.StdEncoding.EncodeToString([]byte(cleanFiles[p])), "message": commitMsg}
		var existing shaResp
		if s.doJSON(ctx, apiBase, http.MethodGet, repoPrefix+"/contents/"+escapedPath+"?ref="+url.QueryEscape(branch), nil, &existing) == nil && existing.SHA != "" {
			method, payload["sha"] = http.MethodPut, existing.SHA
		}
		var writeResp struct {
			Commit shaResp `json:"commit"`
		}
		if err := s.doJSON(ctx, apiBase, method, repoPrefix+"/contents/"+escapedPath, payload, &writeResp); err != nil {
			return fmt.Errorf("commit file %s: %w", p, err)
		}
		if writeResp.Commit.SHA != "" {
			res.CommitSHA = writeResp.Commit.SHA
		}
	}
	return nil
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
	StatusCode            int
	Code, Summary, Detail string
	Retryable             bool
}

func (e *ForgeError) Error() string {
	if e == nil {
		return ""
	}
	return firstNonEmpty(e.Summary, e.Detail)
}

func classifyForgeHTTPStatus(provider string, statusCode int, endpoint, rawBody string) *ForgeError {
	forgeLabel := "GitHub"
	if p := strings.ToLower(strings.TrimSpace(provider)); p == "gitea" {
		forgeLabel = "Gitea"
	} else if p == "forgejo" {
		forgeLabel = "Forgejo"
	}
	detail := strings.TrimSpace(rawBody)
	lower := strings.ToLower(detail)
	fe := &ForgeError{StatusCode: statusCode, Detail: detail}
	switch statusCode {
	case http.StatusUnauthorized:
		fe.Code, fe.Summary = "forge_auth_failed", forgeLabel+" token invalid or expired"
	case http.StatusForbidden:
		if strings.Contains(lower, "rate limit") || strings.Contains(lower, "secondary rate") {
			fe.StatusCode, fe.Code, fe.Summary, fe.Retryable = http.StatusTooManyRequests, "forge_rate_limited", forgeLabel+" API rate-limited", true
		} else {
			fe.Code, fe.Summary = "forge_forbidden", forgeLabel+" token lacks repository access"
		}
	case http.StatusNotFound:
		fe.Code, fe.Summary = "forge_not_found", "Repository not found or missing access"
	case http.StatusConflict:
		fe.Code, fe.Summary = "forge_conflict", "Branch already exists"
	case http.StatusUnprocessableEntity:
		fe.Code, fe.Summary = "forge_unprocessable", "The external repository rejected the change or review request."
		if strings.Contains(lower, "already exists") || strings.Contains(lower, "reference already exists") {
			fe.Summary = "Branch already exists"
		}
	case http.StatusTooManyRequests:
		fe.Code, fe.Summary, fe.Retryable = "forge_rate_limited", forgeLabel+" API rate-limited", true
	default:
		fe.Code, fe.Retryable, fe.Detail = "forge_error", statusCode >= 500, fmt.Sprintf("%s %s: %s", endpoint, http.StatusText(statusCode), detail)
		if fe.Retryable {
			fe.Summary = forgeLabel + " temporarily unavailable"
		} else {
			fe.Summary = fmt.Sprintf("%s API error (HTTP %d)", forgeLabel, statusCode)
		}
	}
	return fe
}

func (s *Shipper) doJSON(ctx context.Context, base, method, endpoint string, body, out any) error {
	base = firstNonEmpty(strings.TrimRight(base, "/"), "https://api.github.com")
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
		client = httpclient.New(25 * time.Second)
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
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || strings.ContainsRune("/-_.", r) {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "/-.")
	for {
		next := strings.Trim(strings.ReplaceAll(strings.ReplaceAll(out, "..", "-"), "//", "/"), "/-.")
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

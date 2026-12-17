package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/redact"
)

type CICheckFailure struct {
	Name    string `json:"name"`
	LogTail string `json:"log_tail,omitempty"`
}

type CIResult struct {
	Complete bool             `json:"complete"`
	Failures []CICheckFailure `json:"failures,omitempty"`
}

func githubRepository(remote string) string {
	u, err := url.Parse(remote)
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, "github.com") {
		return ""
	}
	owner, repo, ok := strings.Cut(strings.Trim(u.Path, "/"), "/")
	repo = strings.TrimSuffix(repo, ".git")
	if !ok || owner == "" || repo == "" || strings.Contains(repo, "/") || owner == "." || owner == ".." || repo == "." || repo == ".." {
		return ""
	}
	return url.PathEscape(owner) + "/" + url.PathEscape(repo)
}

type githubCheck struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	DetailsURL string `json:"details_url"`
	Output     struct {
		Summary string `json:"summary"`
		Text    string `json:"text"`
	} `json:"output"`
}

func githubCommitCI(ctx context.Context, token, repo, sha string) (CIResult, error) {
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	base := "https://api.github.com/repos/" + repo
	get := func(path string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		return client.Do(req)
	}
	var checks []githubCheck
	for page := 1; ; page++ {
		resp, err := get(fmt.Sprintf("/commits/%s/check-runs?per_page=100&page=%d", url.PathEscape(sha), page))
		if err != nil {
			return CIResult{}, err
		}
		var data struct {
			Checks []githubCheck `json:"check_runs"`
		}
		if resp.StatusCode == http.StatusOK {
			err = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&data)
		} else {
			err = fmt.Errorf("GitHub check runs returned HTTP %d", resp.StatusCode)
		}
		resp.Body.Close()
		if err != nil {
			return CIResult{}, err
		}
		checks = append(checks, data.Checks...)
		if !strings.Contains(resp.Header.Get("Link"), `rel="next"`) {
			break
		}
		if page == 10 {
			return CIResult{}, fmt.Errorf("too many GitHub check runs to verify")
		}
	}
	if len(checks) == 0 {
		return CIResult{}, nil
	}
	for _, check := range checks {
		if check.Status != "completed" {
			return CIResult{}, nil
		}
	}
	result := CIResult{Complete: true}
	for _, check := range checks {
		switch check.Conclusion {
		case "success", "neutral", "skipped":
			continue
		}
		failure := CICheckFailure{Name: cleanCILog(check.Name, token, 160), LogTail: cleanCILog(check.Output.Summary+"\n"+check.Output.Text, token, 2048)}
		if id := githubActionsJob(repo, check.DetailsURL); id != "" && len(result.Failures) < 5 {
			if log := githubActionsLog(ctx, get, id, token); log != "" {
				failure.LogTail = log
			}
		}
		result.Failures = append(result.Failures, failure)
	}
	return result, nil
}

func githubActionsJob(repo, details string) string {
	u, err := url.Parse(details)
	if err != nil || u.Scheme != "https" || u.Host != "github.com" {
		return ""
	}
	prefix, suffix, ok := strings.Cut(u.EscapedPath(), "/actions/runs/")
	if !ok || !strings.EqualFold(prefix, "/"+repo) {
		return ""
	}
	run, job, ok := strings.Cut(suffix, "/job/")
	if _, err := strconv.ParseUint(run, 10, 64); !ok || err != nil {
		return ""
	}
	if _, err := strconv.ParseUint(job, 10, 64); err != nil {
		return ""
	}
	return job
}

func githubActionsLog(ctx context.Context, get func(string) (*http.Response, error), job, token string) string {
	resp, err := get("/actions/jobs/" + job + "/logs")
	if err != nil {
		return ""
	}
	if resp.StatusCode == http.StatusFound {
		location, err := resp.Location()
		resp.Body.Close()
		if err != nil || !trustedGitHubLogURL(location) {
			return ""
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, location.String(), nil)
		if err != nil {
			return ""
		}
		client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err = client.Do(req)
		if err != nil {
			return ""
		}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	var tail []byte
	buf := make([]byte, 8192)
	r := io.LimitReader(resp.Body, (16<<20)+1)
	var total int
	for {
		n, err := r.Read(buf)
		total += n
		tail = append(tail, buf[:n]...)
		if len(tail) > 8192 {
			copy(tail, tail[len(tail)-8192:])
			tail = tail[:8192]
		}
		if total > 16<<20 || err != nil && err != io.EOF {
			return ""
		}
		if err == io.EOF {
			return cleanCILog(string(tail), token, 2048)
		}
	}
}

func trustedGitHubLogURL(u *url.URL) bool {
	host := strings.ToLower(u.Host)
	return u.Scheme == "https" && u.User == nil && (strings.HasSuffix(host, ".blob.core.windows.net") || strings.HasSuffix(host, ".actions.githubusercontent.com"))
}

func cleanCILog(text, token string, limit int) string {
	if token != "" {
		text = strings.ReplaceAll(text, token, "[REDACTED]")
	}
	text = redact.RedactText(text)
	runes := []rune(strings.TrimSpace(text))
	return string(runes[max(0, len(runes)-limit):])
}

package brain

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/janpuc/pantheon/internal/redact"
)

const (
	RemoteJobQueued    = "queued"
	RemoteJobRunning   = "running"
	RemoteJobSucceeded = "succeeded"
	RemoteJobFailed    = "failed"

	RemoteJobLeaseTTL = 15 * time.Minute

	MaxRemoteJobOutputBytes = 128 << 10
)

// ErrRemoteJobConflict reports a stale, wrong-worker, wrong-token, or already terminal remote job completion.
var ErrRemoteJobConflict = errors.New("remote job claim conflict")

// RemoteJob is one queued Mac or remote worker execution that streams into an Agent row.
type RemoteJob struct {
	ID         string          `json:"id"`
	AgentID    string          `json:"agent_id,omitempty"`
	SpaceID    string          `json:"space_id,omitempty"`
	WorkerName string          `json:"worker_name"`
	Repo       string          `json:"repo,omitempty"`
	CommitRev  string          `json:"commit_rev,omitempty"`
	ScriptPath string          `json:"script_path"`
	ArgsJSON   json.RawMessage `json:"args_json,omitempty"`
	Args       []string        `json:"args,omitempty"`
	Status     string          `json:"status"`
	Output     string          `json:"output,omitempty"`
	ExitCode   int             `json:"exit_code"`
	ClaimToken string          `json:"claim_token,omitempty"`
	LeaseUntil *time.Time      `json:"lease_until,omitempty"`
	CreatedAt  time.Time       `json:"created_at"`
	UpdatedAt  time.Time       `json:"updated_at"`
}

const remoteJobCols = `id, agent_id, space_id, worker_name, repo, commit_rev, script_path, args_json, status, output, exit_code, claim_token, lease_until, created_at, updated_at`

func scanRemoteJob(r rowScanner) (RemoteJob, error) {
	var job RemoteJob
	var argsJSON string
	if err := r.Scan(&job.ID, &job.AgentID, &job.SpaceID, &job.WorkerName, &job.Repo, &job.CommitRev, &job.ScriptPath,
		&argsJSON, &job.Status, &job.Output, &job.ExitCode, &job.ClaimToken, &job.LeaseUntil, &job.CreatedAt, &job.UpdatedAt); err != nil {
		return job, err
	}
	if strings.TrimSpace(argsJSON) == "" {
		argsJSON = "[]"
	}
	job.ArgsJSON = json.RawMessage(argsJSON)
	_ = json.Unmarshal([]byte(argsJSON), &job.Args)
	return job, nil
}

// ValidateRemoteScriptPath enforces a safe relative repo script path with no traversal or shell metacharacters.
func ValidateRemoteScriptPath(scriptPath string) error {
	path := strings.TrimSpace(scriptPath)
	if path == "" {
		return fmt.Errorf("script_path is required")
	}
	if strings.HasPrefix(path, "/") || strings.HasPrefix(path, "\\") || strings.ContainsAny(path, "\\\x00\r\n\t ;&|$`()<>\\\"'*?[]{}~!#%^") {
		return fmt.Errorf("script_path contains unsafe characters or is absolute")
	}
	if strings.Contains(path, "..") {
		return fmt.Errorf("script_path must not contain ..")
	}
	for _, r := range path {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || strings.ContainsRune("._/-@+", r) {
			continue
		}
		return fmt.Errorf("script_path contains unsafe character %q", r)
	}
	if strings.HasPrefix(path, "./") {
		path = strings.TrimPrefix(path, "./")
	}
	if path == "" || path == "." || strings.HasPrefix(path, "/") {
		return fmt.Errorf("script_path must be a relative file path")
	}
	return nil
}

func normalizeRemoteJobArgs(job *RemoteJob) (json.RawMessage, error) {
	raw := strings.TrimSpace(string(job.ArgsJSON))
	if raw == "" {
		if len(job.Args) > 0 {
			b, err := json.Marshal(job.Args)
			if err != nil {
				return nil, err
			}
			raw = string(b)
		} else {
			raw = "[]"
		}
	}
	var args []string
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		return nil, fmt.Errorf("args_json must be a JSON array of strings: %w", err)
	}
	if args == nil {
		args = []string{}
	}
	normalized, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	job.Args = args
	return json.RawMessage(normalized), nil
}

// EnqueueRemoteJob inserts a queued worker job for a named remote runner such as hermes.
func (s *Store) EnqueueRemoteJob(ctx context.Context, job *RemoteJob) error {
	if job == nil {
		return fmt.Errorf("remote job is required")
	}
	job.ID = strings.TrimSpace(job.ID)
	if job.ID == "" {
		job.ID = NewID()
	}
	job.AgentID = strings.TrimSpace(job.AgentID)
	job.SpaceID = strings.TrimSpace(job.SpaceID)
	job.WorkerName = strings.TrimSpace(job.WorkerName)
	if job.WorkerName == "" {
		job.WorkerName = "hermes"
	}
	job.Repo = strings.TrimSpace(job.Repo)
	job.CommitRev = strings.TrimSpace(job.CommitRev)
	job.ScriptPath = strings.TrimSpace(job.ScriptPath)
	if err := ValidateRemoteScriptPath(job.ScriptPath); err != nil {
		return err
	}
	argsJSON, err := normalizeRemoteJobArgs(job)
	if err != nil {
		return err
	}
	job.ArgsJSON = argsJSON
	if strings.TrimSpace(job.Status) == "" {
		job.Status = RemoteJobQueued
	}
	if job.Status == RemoteJobQueued {
		job.ClaimToken = ""
		job.LeaseUntil = nil
	}
	now := time.Now().UTC()
	if job.CreatedAt.IsZero() {
		job.CreatedAt = now
	}
	job.UpdatedAt = now
	return s.writeTx(ctx, func(tx *sql.Tx) error {
		if job.AgentID != "" {
			ag, err := scanAgent(tx.QueryRowContext(ctx, s.rebind(`SELECT `+agentCols+` FROM agents WHERE id = ?`), job.AgentID))
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("Agent %s not found", job.AgentID)
			}
			if err != nil {
				return err
			}
			if job.SpaceID == "" {
				job.SpaceID = strings.TrimSpace(ag.SpaceID)
			}
			if strings.TrimSpace(ag.SpaceID) != job.SpaceID {
				return fmt.Errorf("Agent %s does not belong to Space %s", job.AgentID, job.SpaceID)
			}
		}
		_, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO remote_jobs (`+remoteJobCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
			job.ID, job.AgentID, job.SpaceID, job.WorkerName, job.Repo, job.CommitRev, job.ScriptPath,
			string(argsJSON), job.Status, job.Output, job.ExitCode, job.ClaimToken, job.LeaseUntil, job.CreatedAt, job.UpdatedAt)
		return err
	})
}

func newRemoteClaimToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate remote claim token: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

func firstNonEmptyRemote(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// ClaimRemoteJob atomically claims the oldest queued or expired running job for workerName,
// marks it running, and grants a cryptographic claim token with a bounded lease.
func (s *Store) ClaimRemoteJob(ctx context.Context, workerName string) (*RemoteJob, error) {
	workerName = strings.TrimSpace(workerName)
	if workerName == "" {
		return nil, fmt.Errorf("worker name is required")
	}
	token, err := newRemoteClaimToken()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	leaseUntil := now.Add(RemoteJobLeaseTTL)
	var claimed *RemoteJob
	err = s.writeTx(ctx, func(tx *sql.Tx) error {
		q := `SELECT ` + remoteJobCols + ` FROM remote_jobs WHERE worker_name = ? AND (status = ? OR (status = ? AND lease_until IS NOT NULL AND lease_until < ?)) ORDER BY created_at ASC, id ASC LIMIT 1`
		if s.driver == DriverPostgres {
			q += ` FOR UPDATE SKIP LOCKED`
		}
		job, err := scanRemoteJob(tx.QueryRowContext(ctx, s.rebind(q), workerName, RemoteJobQueued, RemoteJobRunning, now))
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, s.rebind(`UPDATE remote_jobs SET status = ?, claim_token = ?, lease_until = ?, updated_at = ? WHERE id = ? AND worker_name = ? AND (status = ? OR (status = ? AND lease_until IS NOT NULL AND lease_until < ?))`),
			RemoteJobRunning, token, leaseUntil, now, job.ID, workerName, RemoteJobQueued, RemoteJobRunning, now)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return nil
		}
		job.Status, job.ClaimToken, job.LeaseUntil, job.UpdatedAt = RemoteJobRunning, token, &leaseUntil, now
		claimed = &job
		return nil
	})
	if err != nil {
		return nil, err
	}
	return claimed, nil
}

// UpdateRemoteJobHeartbeat refreshes updated_at for a running remote job.
func (s *Store) UpdateRemoteJobHeartbeat(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("job id is required")
	}
	res, err := s.exec(ctx, `UPDATE remote_jobs SET updated_at = ? WHERE id = ?`, time.Now().UTC(), id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// SanitizeRemoteJobOutput strips NUL bytes, repairs invalid UTF-8, redacts secrets,
// and keeps the bounded tail that can safely persist in Postgres TEXT.
func SanitizeRemoteJobOutput(text string) string {
	text = strings.ReplaceAll(text, "\x00", "")
	text = strings.ToValidUTF8(text, "\uFFFD")
	text = redact.RedactText(text)
	if len(text) > MaxRemoteJobOutputBytes {
		cut := len(text) - MaxRemoteJobOutputBytes
		for cut < len(text) && !utf8.RuneStart(text[cut]) {
			cut++
		}
		text = text[cut:]
	}
	return text
}

// CompleteRemoteJob records exit status and output for the worker and claim token that
// hold the running lease, updates the Agent row, and streams agent.step plus agent.finished
// ordered events so remote jobs appear in the same Glass Pane row.
func (s *Store) CompleteRemoteJob(ctx context.Context, id, workerName, claimToken string, exitCode int, output string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("job id is required")
	}
	workerName = strings.TrimSpace(workerName)
	claimToken = strings.TrimSpace(claimToken)
	if workerName == "" || claimToken == "" {
		return fmt.Errorf("%w: worker_name and claim_token are required", ErrRemoteJobConflict)
	}
	output = SanitizeRemoteJobOutput(output)
	now := time.Now().UTC()
	status := RemoteJobSucceeded
	if exitCode != 0 {
		status = RemoteJobFailed
	}
	var events []OrderedEvent
	err := s.writeTx(ctx, func(tx *sql.Tx) error {
		job, err := scanRemoteJob(tx.QueryRowContext(ctx, s.rebind(`SELECT `+remoteJobCols+` FROM remote_jobs WHERE id = ? AND status = ? AND worker_name = ? AND claim_token = ?`),
			id, RemoteJobRunning, workerName, claimToken))
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: remote job %s is not running for worker %s with this claim token", ErrRemoteJobConflict, id, workerName)
		}
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, s.rebind(`UPDATE remote_jobs SET status = ?, output = ?, exit_code = ?, lease_until = NULL, updated_at = ? WHERE id = ? AND status = ? AND worker_name = ? AND claim_token = ?`),
			status, output, exitCode, now, id, RemoteJobRunning, workerName, claimToken)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return fmt.Errorf("%w: remote job %s was already finalized", ErrRemoteJobConflict, id)
		}
		if strings.TrimSpace(job.AgentID) != "" {
			if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE agents SET status = ?, result_id = ?, finished_at = ? WHERE id = ?`),
				status, job.ID, now, job.AgentID); err != nil {
				return err
			}
		}
		if strings.TrimSpace(job.AgentID) != "" || strings.TrimSpace(job.SpaceID) != "" {
			excerpt := truncateRemoteOutput(output, 1000)
			stepData, err := json.Marshal(map[string]any{
				"kind": "remote_worker", "agent_id": job.AgentID, "run_id": job.AgentID, "tool": "remote_worker",
				"status": status, "worker_name": job.WorkerName, "job_id": job.ID, "repo": job.Repo,
				"commit_rev": job.CommitRev, "script_path": job.ScriptPath, "exit_code": exitCode,
				"output": excerpt, "timestamp": now,
			})
			if err != nil {
				return err
			}
			stepEv, err := s.appendOrderedEventTx(ctx, tx, OrderedEventInput{
				SpaceID: job.SpaceID, AgentID: job.AgentID, RunID: job.AgentID, Kind: EventAgentStep, Data: stepData,
			})
			if err != nil {
				return err
			}
			events = append(events, stepEv)
			summary := "Remote worker job succeeded."
			if exitCode != 0 {
				summary = "Remote worker job failed."
			}
			if excerpt != "" {
				summary += " " + excerpt
			}
			finishData, err := json.Marshal(map[string]any{
				"agent_id": job.AgentID, "run_id": job.AgentID, "status": status, "result_id": job.ID,
				"job_id": job.ID, "worker_name": job.WorkerName, "exit_code": exitCode,
				"summary": truncateRemoteOutput(summary, 1200), "timestamp": now,
			})
			if err != nil {
				return err
			}
			finishEv, err := s.appendOrderedEventTx(ctx, tx, OrderedEventInput{
				SpaceID: job.SpaceID, AgentID: job.AgentID, RunID: job.AgentID, Kind: EventAgentFinished, Data: finishData,
			})
			if err != nil {
				return err
			}
			events = append(events, finishEv)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, ev := range events {
		s.emitOrderedPulse(ev)
	}
	return nil
}

func truncateRemoteOutput(text string, limit int) string {
	trimmed := strings.TrimSpace(text)
	if limit > 0 && len(trimmed) > limit {
		return trimmed[:limit] + " [truncated]"
	}
	return trimmed
}

// GetRemoteJob loads one queued or completed remote job.
func (s *Store) GetRemoteJob(ctx context.Context, id string) (*RemoteJob, error) {
	return scanOne(s.queryRow(ctx, `SELECT `+remoteJobCols+` FROM remote_jobs WHERE id = ?`, strings.TrimSpace(id)), scanRemoteJob)
}

// ListRemoteJobs lists remote jobs with optional worker and status filters.
func (s *Store) ListRemoteJobs(ctx context.Context, workerName, status string, limit int) ([]RemoteJob, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := `SELECT ` + remoteJobCols + ` FROM remote_jobs`
	var conds []string
	var args []any
	if worker := strings.TrimSpace(workerName); worker != "" {
		conds = append(conds, `worker_name = ?`)
		args = append(args, worker)
	}
	if st := strings.TrimSpace(status); st != "" {
		conds = append(conds, `status = ?`)
		args = append(args, st)
	}
	if len(conds) > 0 {
		q += ` WHERE ` + strings.Join(conds, ` AND `)
	}
	q += ` ORDER BY created_at ASC, id ASC LIMIT ?`
	args = append(args, limit)
	out, err := queryAll(ctx, s, q, scanRemoteJob, args...)
	if out == nil {
		out = []RemoteJob{}
	}
	return out, err
}

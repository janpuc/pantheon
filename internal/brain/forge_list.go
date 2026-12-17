package brain

import (
	"context"
	"strings"
	"time"
)

type ForgeChangeSummary struct {
	ForgeChange
	FileCount   int
	Model       string
	RouteReason string
	StepDone    int
	CurrentStep string
	RunStarted  *time.Time
	RunFinished *time.Time
}

// ListForgeChangeSummaries loads change and rail metadata without transferring file bodies or diffs.
func (s *Store) ListForgeChangeSummaries(ctx context.Context, spaceID string, status ForgeChangeStatus, limit int) ([]ForgeChangeSummary, error) {
	if limit <= 0 {
		limit = 80
	}
	spaceID = strings.TrimSpace(spaceID)
	status = ForgeChangeStatus(strings.TrimSpace(string(status)))
	return queryAll(ctx, s, forgeChangeSummaryQuery(), func(r rowScanner) (ForgeChangeSummary, error) {
		var out ForgeChangeSummary
		var err error
		out.ForgeChange, err = scanForgeChangeWith(r, &out.FileCount, &out.Model, &out.RouteReason, &out.StepDone, &out.CurrentStep, &out.RunStarted, &out.RunFinished)
		return out, err
	}, spaceID, spaceID, status, status, limit)
}

// forgeChangeSummaryQuery builds the list query. The stored file bodies are never parsed
// by it: Postgres rejects a NUL character when it converts them to jsonb, and one such
// change would fail the whole list. The file count comes from the column filled on write.
func forgeChangeSummaryQuery() string {
	cols := strings.NewReplacer("diff_ast", "'' AS diff_ast", "diff_text", "'' AS diff_text", ", files_json,", ", '{}' AS files_json,", ", brief,", ", '' AS brief,").Replace(forgeChangeCols)
	return `WITH selected AS (
		SELECT ` + cols + `, file_count
		FROM forge_changes WHERE (?='' OR space_id=?) AND (?='' OR status=?)
		ORDER BY updated_at DESC, id LIMIT ?
	), steps AS (
		SELECT run_id, phase, finished_at, status, step_name, model, route_reason,
		ROW_NUMBER() OVER (PARTITION BY run_id, status ORDER BY seq DESC, started_at DESC, id DESC) AS step_rank
		FROM run_steps WHERE run_id IN (SELECT run_id FROM selected WHERE run_id<>'')
	), rail AS (
		SELECT run_id, COUNT(DISTINCT CASE WHEN finished_at IS NOT NULL AND phase IN ('sandbox','generate','verify','finish') THEN phase END) AS step_done
		FROM steps GROUP BY run_id
	)
	SELECT selected.*, COALESCE(NULLIF(st.model,''), r.model, ''),
		CASE WHEN st.model<>'' THEN st.route_reason ELSE COALESCE(r.route_reason,'') END,
		COALESCE(rail.step_done,0), COALESCE(st.step_name,''), r.started_at, r.finished_at
	FROM selected LEFT JOIN runs r ON r.id=selected.run_id
	LEFT JOIN rail ON rail.run_id=r.id
	LEFT JOIN steps st ON r.status IN ('queued','running') AND st.run_id=r.id AND st.step_rank=1 AND st.status='running'
	ORDER BY selected.updated_at DESC, selected.id`
}

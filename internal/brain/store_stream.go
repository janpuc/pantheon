package brain

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"time"
)

// --- Events (Append-Only WAL) ---

const eventCols = `id, session_id, parent_event_id, project_id, run_id, kind, payload_json, compiled, created_at`

func scanEvent(r rowScanner) (Event, error) {
	var ev Event
	var kind, payload string
	if err := r.Scan(&ev.ID, &ev.SessionID, &ev.ParentEventID, &ev.ProjectID, &ev.RunID, &kind, &payload, &ev.Compiled, &ev.CreatedAt); err != nil {
		return ev, err
	}
	ev.Kind, ev.Payload = EventKind(kind), json.RawMessage(payload)
	return ev, nil
}

func (s *Store) AppendEvent(ctx context.Context, ev *Event) error {
	setDefault(&ev.ID, NewID())
	setDefault(&ev.CreatedAt, time.Now().UTC())
	if len(ev.Payload) == 0 {
		ev.Payload = json.RawMessage(`{}`)
	}
	if err := s.execErr(ctx, `INSERT INTO events (`+eventCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ev.ID, ev.SessionID, ev.ParentEventID, ev.ProjectID, ev.RunID, string(ev.Kind), string(ev.Payload), ev.Compiled, ev.CreatedAt); err != nil {
		return err
	}
	s.notify(ctx, PulseStreamEvent, ev.ProjectID, ev.ID)
	return nil
}

// ConversationKinds are the events a conversation shows and the chat model reads. Work
// progress (agent.*, result.*) belongs to the agent view and the work cards, not here.
var ConversationKinds = []EventKind{EventUserMsg, EventAssistantMsg, EventRunCard, EventLocalCmd, EventTurnError}

// ListEvents returns the latest conversation events of one place, oldest first. A place is a
// Space, or the global Stream when projectID is empty. Places never mix.
func (s *Store) ListEvents(ctx context.Context, projectID string, limit int) ([]Event, error) {
	if limit <= 0 {
		limit = 50
	}
	kinds := make([]string, len(ConversationKinds))
	for i, k := range ConversationKinds {
		kinds[i] = "'" + string(k) + "'"
	}
	out, err := queryFiltered(ctx, s, `SELECT `+eventCols+` FROM events`, `ORDER BY created_at DESC, id DESC`, limit, scanEvent,
		filterCond{"project_id = ?", projectID, true}, filterCond{"kind IN (" + strings.Join(kinds, ", ") + ")", nil, true})
	slices.Reverse(out)
	return out, err
}

func (s *Store) ListUncompiledEvents(ctx context.Context, projectID string, limit int) ([]Event, error) {
	if limit <= 0 {
		limit = 100
	}
	return queryFiltered(ctx, s, `SELECT `+eventCols+` FROM events WHERE compiled = FALSE`, `ORDER BY created_at ASC`, limit, scanEvent, filterCond{"project_id = ?", projectID, projectID != ""})
}

func (s *Store) MarkEventsCompiled(ctx context.Context, ids []string) error {
	for _, id := range ids {
		if err := s.execErr(ctx, `UPDATE events SET compiled = TRUE WHERE id = ?`, id); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) ListScopesWithUncompiledEvents(ctx context.Context, threshold int) ([]string, error) {
	if threshold <= 0 {
		threshold = DefaultAutoCompactThreshold
	}
	return queryAll(ctx, s, `SELECT project_id, COUNT(*) AS cnt FROM events WHERE compiled = FALSE GROUP BY project_id HAVING COUNT(*) >= ? ORDER BY cnt DESC`,
		func(r rowScanner) (string, error) {
			var pid string
			var cnt int
			return pid, r.Scan(&pid, &cnt)
		}, threshold)
}

func (s *Store) DeleteLastStreamTurn(ctx context.Context, projectID string) (int, error) {
	type pair struct {
		id   string
		kind EventKind
	}
	recent, err := queryAll(ctx, s, `SELECT id, kind FROM events WHERE project_id = ? AND kind IN (?, ?) ORDER BY created_at DESC, id DESC LIMIT 2`,
		func(r rowScanner) (pair, error) {
			var p pair
			return p, r.Scan(&p.id, &p.kind)
		},
		projectID, string(EventUserMsg), string(EventAssistantMsg))
	if err != nil || len(recent) == 0 {
		return 0, err
	}
	toDelete := []string{recent[0].id}
	if recent[0].kind == EventAssistantMsg && len(recent) > 1 && recent[1].kind == EventUserMsg {
		toDelete = append(toDelete, recent[1].id)
	}
	removed := 0
	for _, id := range toDelete {
		if s.execErr(ctx, `DELETE FROM events WHERE id = ?`, id) == nil {
			removed++
		}
	}
	if removed > 0 {
		s.notify(ctx, PulseStreamEvent, projectID, "")
	}
	return removed, nil
}

// --- Claims & Vectors ---

func encodeVector(v []float32) []byte {
	if len(v) == 0 {
		return nil
	}
	b := make([]byte, len(v)*4)
	for i, f := range v {
		binary.LittleEndian.PutUint32(b[i*4:], math.Float32bits(f))
	}
	return b
}

func decodeVector(b []byte) []float32 {
	if len(b) == 0 || len(b)%4 != 0 {
		return nil
	}
	v := make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:]))
	}
	return v
}

func cosineSimilarity(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, normA, normB float64
	for i := range a {
		fa, fb := float64(a[i]), float64(b[i])
		dot, normA, normB = dot+fa*fb, normA+fa*fa, normB+fb*fb
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	return dot / (math.Sqrt(normA) * math.Sqrt(normB))
}

const claimCols = `id, scope, layer, statement, provenance_json, status, superseded_by, confidence, verify_cmd, expires_at, embedding, created_at, updated_at, author, about_json, model`

func scanClaim(r rowScanner) (Claim, error) {
	var c Claim
	var layer, prov, status, about string
	var emb []byte
	if err := r.Scan(&c.ID, &c.Scope, &layer, &c.Statement, &prov, &status, &c.SupersededBy, &c.Confidence, &c.VerifyCmd, &c.ExpiresAt, &emb, &c.CreatedAt, &c.UpdatedAt, &c.Author, &about, &c.Model); err != nil {
		return c, err
	}
	c.Scope = canonicalClaimScope(c.Scope)
	c.Layer, c.Status, c.Embedding = ClaimLayer(layer), ClaimStatus(status), decodeVector(emb)
	unmarshalInto(prov, &c.Provenance)
	unmarshalInto(about, &c.About)
	return c, nil
}

func (s *Store) CreateClaim(ctx context.Context, c *Claim) error {
	now := time.Now().UTC()
	setDefault(&c.ID, NewID())
	c.Scope = defaultStr(canonicalClaimScope(c.Scope), "global")
	setDefault(&c.Layer, LayerWorldFact)
	setDefault(&c.Status, ClaimActive)
	if c.Confidence <= 0 {
		c.Confidence = 0.8
	}
	c.Statement, c.CreatedAt, c.UpdatedAt = c.Statement[:min(len(c.Statement), 500)], now, now
	c.About = cleanAbout(c.About, c.Scope)
	return s.execErr(ctx, `INSERT INTO claims (`+claimCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.Scope, string(c.Layer), c.Statement, marshalJSON(c.Provenance), string(c.Status), c.SupersededBy, c.Confidence, c.VerifyCmd, c.ExpiresAt, encodeVector(c.Embedding), c.CreatedAt, c.UpdatedAt, c.Author, marshalJSON(c.About), c.Model)
}

// ClaimFilter narrows a message board query by scope, author, model or limit.
type ClaimFilter struct {
	Scope      string
	Author     string
	Model      string
	ActiveOnly bool
	Limit      int
}

func (s *Store) ListClaims(ctx context.Context, scope string, activeOnly bool) ([]Claim, error) {
	return s.ListClaimsFiltered(ctx, ClaimFilter{Scope: scope, ActiveOnly: activeOnly})
}

func (s *Store) ListClaimsFiltered(ctx context.Context, f ClaimFilter) ([]Claim, error) {
	q := `SELECT ` + claimCols + ` FROM claims WHERE 1 = 1`
	var args []any
	if canonical, legacy := claimScopePair(f.Scope); canonical != "" {
		q += ` AND scope IN (?, ?)`
		args = append(args, canonical, legacy)
	}
	if f.ActiveOnly {
		q += ` AND status = 'active'`
	}
	if author := strings.TrimSpace(f.Author); author != "" {
		q += ` AND author = ?`
		args = append(args, author)
	}
	if model := strings.TrimSpace(f.Model); model != "" {
		q += ` AND model = ?`
		args = append(args, model)
	}
	q += ` ORDER BY updated_at DESC, confidence DESC`
	if f.Limit > 0 {
		q += ` LIMIT ?`
		args = append(args, f.Limit)
	}
	return queryAll(ctx, s, q, scanClaim, args...)
}

func (s *Store) SearchClaims(ctx context.Context, scope, query string, queryVec []float32, limit int) ([]Claim, error) {
	return s.searchClaimsRRF(ctx, scope, query, queryVec, limit)
}

func (s *Store) UpdateClaimStatus(ctx context.Context, id string, status ClaimStatus) error {
	return s.execErr(ctx, `UPDATE claims SET status = ?, updated_at = ? WHERE id = ?`, string(status), time.Now().UTC(), id)
}

func (s *Store) UpdateClaimEmbedding(ctx context.Context, id string, vec []float32) error {
	return s.execErr(ctx, `UPDATE claims SET embedding = ?, updated_at = ? WHERE id = ?`, encodeVector(vec), time.Now().UTC(), id)
}

// --- Compiled Contexts ---

func (s *Store) UpsertCompiledContext(ctx context.Context, cc *CompiledContext) error {
	setDefault(&cc.CompiledAt, time.Now().UTC())
	return s.execErr(ctx, `INSERT INTO compiled_contexts (scope, version, packet_markdown, token_count, last_event_id, compiled_at) VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT(scope) DO UPDATE SET version=excluded.version, packet_markdown=excluded.packet_markdown, token_count=excluded.token_count, last_event_id=excluded.last_event_id, compiled_at=excluded.compiled_at`,
		cc.Scope, cc.Version, cc.PacketMarkdown, cc.TokenCount, cc.LastEventID, cc.CompiledAt)
}

func (s *Store) GetCompiledContext(ctx context.Context, scope string) (*CompiledContext, error) {
	return scanOne(s.queryRow(ctx, `SELECT scope, version, packet_markdown, token_count, last_event_id, compiled_at FROM compiled_contexts WHERE scope = ?`, scope),
		func(r rowScanner) (CompiledContext, error) {
			var cc CompiledContext
			return cc, r.Scan(&cc.Scope, &cc.Version, &cc.PacketMarkdown, &cc.TokenCount, &cc.LastEventID, &cc.CompiledAt)
		})
}

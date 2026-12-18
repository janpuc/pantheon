package brain

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type LessonKind string

const (
	LessonKindPositive LessonKind = "positive"
	LessonKindNegative LessonKind = "negative"
	LessonKindCaution  LessonKind = "caution"
)

func (k LessonKind) valid() bool {
	return k == LessonKindPositive || k == LessonKindNegative || k == LessonKindCaution
}

type LessonStatus string

const (
	LessonStatusCandidate LessonStatus = "candidate"
	LessonStatusAdopted   LessonStatus = "adopted"
	LessonStatusRetired   LessonStatus = "retired"
)

const (
	LessonSourceForgeChange = "forge_change"
	LessonSourceRun         = "run"
)

var ErrLessonInvalid = errors.New("lesson requires a cue, an action, and an evidence source")

type Lesson struct {
	ID              string           `json:"id"`
	SpaceID         string           `json:"space_id"`
	Kind            LessonKind       `json:"kind"`
	Cue             string           `json:"cue"`
	Action          string           `json:"action"`
	Status          LessonStatus     `json:"status"`
	Support         int              `json:"support"`
	DedupeKey       string           `json:"dedupe_key"`
	StatusActor     string           `json:"status_actor,omitempty"`
	StatusChangedAt *time.Time       `json:"status_changed_at,omitempty"`
	EvidenceCount   int              `json:"evidence_count"`
	CreatedAt       time.Time        `json:"created_at"`
	UpdatedAt       time.Time        `json:"updated_at"`
	Evidence        []LessonEvidence `json:"evidence,omitempty"`
}

type LessonEvidence struct {
	LessonID    string     `json:"lesson_id,omitempty"`
	SourceKind  string     `json:"source_kind"`
	SourceID    string     `json:"source_id"`
	Detail      string     `json:"detail,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	WithdrawnAt *time.Time `json:"withdrawn_at,omitempty"`
}

const lessonCapacity = 320

// LessonLine strips control characters, flattens text to one line, and caps
// the result at maxRunes.
func LessonLine(raw string, maxRunes int) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			b.WriteByte(' ')
			continue
		}
		b.WriteRune(r)
	}
	line := strings.Join(strings.Fields(b.String()), " ")
	if maxRunes > 0 && utf8.RuneCountInString(line) > maxRunes {
		line = string([]rune(line)[:maxRunes])
	}
	return strings.TrimSpace(line)
}

// LessonDedupeKey identifies one lesson identity over space, kind, cue, and action.
func LessonDedupeKey(spaceID string, kind LessonKind, cue, action string) string {
	sum := sha256.Sum256([]byte(spaceID + "\x00" + string(kind) + "\x00" + cue + "\x00" + action))
	return fmt.Sprintf("%x", sum[:])
}

func normalizeLessonInput(l *Lesson, ev *LessonEvidence) error {
	if l == nil || ev == nil {
		return ErrLessonInvalid
	}
	l.SpaceID = LessonLine(l.SpaceID, 160)
	l.Cue = LessonLine(l.Cue, 0)
	l.Action = LessonLine(l.Action, lessonCapacity)
	ev.SourceKind = LessonLine(ev.SourceKind, 40)
	ev.SourceID = LessonLine(ev.SourceID, 160)
	ev.Detail = LessonLine(ev.Detail, 400)
	if l.Cue == "" || l.Action == "" || ev.SourceKind == "" || ev.SourceID == "" {
		return ErrLessonInvalid
	}
	if l.Kind == "" {
		l.Kind = LessonKindPositive
	}
	if !l.Kind.valid() {
		return fmt.Errorf("%w: unknown lesson kind %q", ErrLessonInvalid, l.Kind)
	}
	if l.Status == "" {
		l.Status = LessonStatusCandidate
	}
	switch l.Status {
	case LessonStatusCandidate, LessonStatusAdopted, LessonStatusRetired:
	default:
		return fmt.Errorf("%w: unknown lesson status %q", ErrLessonInvalid, l.Status)
	}
	l.DedupeKey = LessonDedupeKey(l.SpaceID, l.Kind, l.Cue, l.Action)
	return nil
}

// AdmitLesson applies the admission gate and stores a lesson with one evidence row.
// Repeated evidence for the same dedupe key is idempotent and raises support only
// when a new live evidence source appears.
func (s *Store) AdmitLesson(ctx context.Context, l *Lesson, ev *LessonEvidence) (*Lesson, error) {
	if err := normalizeLessonInput(l, ev); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	if l.ID == "" {
		l.ID = NewID()
	}
	if l.CreatedAt.IsZero() {
		l.CreatedAt = now
	}
	l.UpdatedAt = now
	var savedID string
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO lessons (id, space_id, kind, cue, action, status, support, dedupe_key, status_actor, status_changed_at, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?, ?) ON CONFLICT(dedupe_key) DO NOTHING`),
			l.ID, l.SpaceID, string(l.Kind), l.Cue, l.Action, string(l.Status), l.DedupeKey, l.StatusActor, l.StatusChangedAt, l.CreatedAt, l.UpdatedAt); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, s.rebind(`SELECT id FROM lessons WHERE dedupe_key = ?`), l.DedupeKey).Scan(&savedID); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO lesson_evidence (lesson_id, source_kind, source_id, detail, created_at) VALUES (?, ?, ?, ?, ?) ON CONFLICT(lesson_id, source_kind, source_id) DO NOTHING`),
			savedID, ev.SourceKind, ev.SourceID, ev.Detail, now)
		if err != nil {
			return err
		}
		inserted, err := res.RowsAffected()
		if err != nil || inserted == 0 {
			return err
		}
		return s.refreshLessonSupport(ctx, tx, savedID, now)
	})
	if err != nil {
		return nil, err
	}
	return s.GetLesson(ctx, savedID)
}

func (s *Store) refreshLessonSupport(ctx context.Context, tx *sql.Tx, lessonID string, now time.Time) error {
	var live int
	if err := tx.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM lesson_evidence WHERE lesson_id = ? AND withdrawn_at IS NULL`), lessonID).Scan(&live); err != nil {
		return err
	}
	if live == 0 {
		_, err := tx.ExecContext(ctx, s.rebind(`UPDATE lessons SET support = 0, status = ?, status_actor = 'system', status_changed_at = ?, updated_at = ? WHERE id = ?`),
			string(LessonStatusRetired), now, now, lessonID)
		return err
	}
	_, err := tx.ExecContext(ctx, s.rebind(`UPDATE lessons SET support = ?, updated_at = ? WHERE id = ?`), live, now, lessonID)
	return err
}

const lessonSelect = `SELECT l.id, l.space_id, l.kind, l.cue, l.action, l.status, l.support, l.dedupe_key, l.status_actor, l.status_changed_at, l.created_at, l.updated_at, (SELECT COUNT(*) FROM lesson_evidence e WHERE e.lesson_id = l.id AND e.withdrawn_at IS NULL) FROM lessons l`

func scanLesson(r rowScanner) (Lesson, error) {
	var l Lesson
	var kind, status string
	if err := r.Scan(&l.ID, &l.SpaceID, &kind, &l.Cue, &l.Action, &status, &l.Support, &l.DedupeKey, &l.StatusActor, &l.StatusChangedAt, &l.CreatedAt, &l.UpdatedAt, &l.EvidenceCount); err != nil {
		return l, err
	}
	l.Kind, l.Status = LessonKind(kind), LessonStatus(status)
	return l, nil
}

func (s *Store) GetLesson(ctx context.Context, id string) (*Lesson, error) {
	return scanOne(s.queryRow(ctx, lessonSelect+` WHERE l.id = ?`, id), scanLesson)
}

func (s *Store) ListLessons(ctx context.Context, spaceID string) ([]Lesson, error) {
	out, err := queryAll(ctx, s, lessonSelect+` WHERE l.space_id = ? ORDER BY l.support DESC, l.updated_at DESC, l.id DESC`, scanLesson, strings.TrimSpace(spaceID))
	if out == nil {
		out = []Lesson{}
	}
	return out, err
}

func (s *Store) ListLessonEvidence(ctx context.Context, lessonID string) ([]LessonEvidence, error) {
	out, err := queryAll(ctx, s, `SELECT lesson_id, source_kind, source_id, detail, created_at, withdrawn_at FROM lesson_evidence WHERE lesson_id = ? ORDER BY created_at ASC, source_kind ASC, source_id ASC`, func(r rowScanner) (LessonEvidence, error) {
		var ev LessonEvidence
		return ev, r.Scan(&ev.LessonID, &ev.SourceKind, &ev.SourceID, &ev.Detail, &ev.CreatedAt, &ev.WithdrawnAt)
	}, lessonID)
	if out == nil {
		out = []LessonEvidence{}
	}
	return out, err
}

// SetLessonStatus records a human adoption or retirement and its actor.
func (s *Store) SetLessonStatus(ctx context.Context, id string, status LessonStatus, actor string) (*Lesson, error) {
	if status != LessonStatusAdopted && status != LessonStatusRetired {
		return nil, fmt.Errorf("%w: status must be adopted or retired", ErrLessonInvalid)
	}
	actor = LessonLine(actor, 120)
	if actor == "" {
		actor = "user"
	}
	now := time.Now().UTC()
	res, err := s.exec(ctx, `UPDATE lessons SET status = ?, status_actor = ?, status_changed_at = ?, updated_at = ? WHERE id = ?`,
		string(status), actor, now, now, strings.TrimSpace(id))
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return nil, err
	} else if n == 0 {
		return nil, sql.ErrNoRows
	}
	return s.GetLesson(ctx, id)
}

// RecordLessonUsage records which lessons were selected for a run in shadow or inject mode.
func (s *Store) RecordLessonUsage(ctx context.Context, lessonIDs []string, runID, mode string) error {
	runID, mode = LessonLine(runID, 160), LessonLine(mode, 24)
	if runID == "" || mode == "" {
		return nil
	}
	now := time.Now().UTC()
	return s.inTx(ctx, func(tx *sql.Tx) error {
		for _, id := range lessonIDs {
			if strings.TrimSpace(id) == "" {
				continue
			}
			if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO lesson_usage (lesson_id, run_id, mode, created_at) VALUES (?, ?, ?, ?) ON CONFLICT(lesson_id, run_id, mode) DO NOTHING`), id, runID, mode, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// WithdrawLessonEvidence withdraws one evidence source and retires a lesson with no live evidence left.
func (s *Store) WithdrawLessonEvidence(ctx context.Context, lessonID, sourceKind, sourceID string) error {
	now := time.Now().UTC()
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE lesson_evidence SET withdrawn_at = ? WHERE lesson_id = ? AND source_kind = ? AND source_id = ? AND withdrawn_at IS NULL`),
			now, lessonID, sourceKind, sourceID); err != nil {
			return err
		}
		return s.refreshLessonSupport(ctx, tx, lessonID, now)
	})
}

func (s *Store) withdrawLessonLiveEvidence(ctx context.Context, tx *sql.Tx, lessonID string, now time.Time) error {
	if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE lesson_evidence SET withdrawn_at = ? WHERE lesson_id = ? AND withdrawn_at IS NULL`), now, lessonID); err != nil {
		return err
	}
	return s.refreshLessonSupport(ctx, tx, lessonID, now)
}

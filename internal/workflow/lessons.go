package workflow

import (
	"context"
	"log/slog"
	"os"
	"strings"

	"github.com/janpuc/pantheon/internal/brain"
)

const (
	lessonsModeOff    = "off"
	lessonsModeShadow = "shadow"
	lessonsModeInject = "inject"
)

func lessonsMode() string {
	switch mode := strings.ToLower(strings.TrimSpace(os.Getenv("PANTHEON_LESSONS"))); mode {
	case lessonsModeOff, lessonsModeShadow, lessonsModeInject:
		return mode
	case "":
		return lessonsModeShadow
	default:
		return lessonsModeShadow
	}
}

func (m *Manager) logLessonsWarning(msg string, err error, attrs ...any) {
	logger := m.Logger
	if logger == nil {
		logger = slog.Default()
	}
	args := append([]any{"err", err}, attrs...)
	logger.Warn(msg, args...)
}

func (m *Manager) applyLessonsToSystem(ctx context.Context, in RunInput, system string) string {
	if m.Brain == nil || m.Brain.Store == nil {
		return system
	}
	mode := lessonsMode()
	if mode == lessonsModeOff {
		return system
	}
	statuses := []brain.LessonStatus{brain.LessonStatusCandidate, brain.LessonStatusAdopted}
	if mode == lessonsModeInject {
		statuses = []brain.LessonStatus{brain.LessonStatusAdopted}
	}
	lessons, err := m.Brain.Store.SelectLessons(ctx, in.ProjectID, statuses, 8)
	if err != nil {
		m.logLessonsWarning("select lessons failed", err, "space_id", in.ProjectID, "mode", mode)
		return system
	}
	if len(lessons) == 0 {
		return system
	}
	ids := make([]string, len(lessons))
	for i, lesson := range lessons {
		ids[i] = lesson.ID
	}
	if err := m.Brain.Store.RecordLessonUsage(ctx, ids, in.RunID, mode); err != nil {
		m.logLessonsWarning("record lesson usage failed", err, "space_id", in.ProjectID, "run_id", in.RunID, "mode", mode)
	}
	if mode != lessonsModeInject {
		return system
	}
	if block := brain.RenderLessonsBlock(lessons); block != "" {
		return system + "\n\n" + block
	}
	return system
}

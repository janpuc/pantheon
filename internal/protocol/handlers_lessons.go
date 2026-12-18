package protocol

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"github.com/janpuc/pantheon/internal/auth"
	"github.com/janpuc/pantheon/internal/brain"
)

func (s *Server) handleListSpaceLessons() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		spaceID := strings.TrimSpace(r.PathValue("id"))
		if spaceID == "" {
			return nil, errStatus(http.StatusBadRequest, "space id is required")
		}
		lessons, err := s.Brain.Store.ListLessons(r.Context(), spaceID)
		if err != nil {
			return nil, err
		}
		for i := range lessons {
			if evidence, eerr := s.Brain.Store.ListLessonEvidence(r.Context(), lessons[i].ID); eerr == nil {
				lessons[i].Evidence = evidence
			}
		}
		selected, err := s.Brain.Store.SelectLessons(r.Context(), spaceID, nil, 8)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"space_id":       spaceID,
			"lessons":        nonNil(lessons),
			"count":          len(lessons),
			"rendered_block": brain.RenderLessonsBlock(selected),
		}, nil
	})
}

func (s *Server) handleSetLessonStatus() http.HandlerFunc {
	return jsonEP(http.StatusOK, func(r *http.Request, req struct {
		Status brain.LessonStatus `json:"status"`
	}) (any, error) {
		status := brain.LessonStatus(strings.ToLower(strings.TrimSpace(string(req.Status))))
		if status != brain.LessonStatusAdopted && status != brain.LessonStatusRetired {
			return nil, errStatus(http.StatusBadRequest, "status must be adopted or retired")
		}
		id := strings.TrimSpace(r.PathValue("id"))
		if id == "" {
			return nil, errStatus(http.StatusBadRequest, "lesson id is required")
		}
		actor := "user"
		if identity := auth.IdentityFromContext(r.Context()); identity != nil {
			if subject := strings.TrimSpace(identity.Subject); subject != "" {
				actor = subject
			}
		}
		lesson, err := s.Brain.Store.SetLessonStatus(r.Context(), id, status, actor)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, wrapNotFound(err, "lesson", id, http.StatusInternalServerError)
		}
		if errors.Is(err, brain.ErrLessonInvalid) {
			return nil, wrapErr(http.StatusBadRequest, err)
		}
		if err != nil {
			return nil, err
		}
		if evidence, eerr := s.Brain.Store.ListLessonEvidence(r.Context(), lesson.ID); eerr == nil {
			lesson.Evidence = evidence
		}
		return map[string]any{"lesson": lesson, "actor": actor}, nil
	})
}

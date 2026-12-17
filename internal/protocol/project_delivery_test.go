package protocol

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
)

func TestProjectDeliveryAPI(t *testing.T) {
	_, h := newTestForgeServer(t, "")
	created := forgeRequest(h, http.MethodPost, "/api/v1/projects", `{"id":"delivery-test"}`)
	var project brain.Project
	if err := json.Unmarshal(created.Body.Bytes(), &project); err != nil || created.Code != http.StatusCreated || project.Delivery != brain.DeliveryAuto {
		t.Fatalf("default Space: %d %s %v", created.Code, created.Body, err)
	}
	const path = "/api/v1/projects/delivery-test/delivery"
	for _, tc := range []struct {
		body string
		code int
	}{
		{`{"delivery":"invalid"}`, http.StatusBadRequest},
		{`{"delivery":"review"}`, http.StatusOK},
	} {
		r := forgeRequest(h, http.MethodPut, path, tc.body)
		if r.Code != tc.code {
			t.Fatalf("setting delivery %s: %d %s", tc.body, r.Code, r.Body)
		}
	}
	_ = forgeRequest(h, http.MethodPost, "/api/v1/projects", `{"id":"delivery-test","name":"Renamed"}`)
	detail := forgeRequest(h, http.MethodGet, "/api/v1/projects/delivery-test", "")
	var saved struct{ Project brain.Project }
	if err := json.Unmarshal(detail.Body.Bytes(), &saved); err != nil || detail.Code != http.StatusOK || saved.Project.Delivery != brain.DeliveryReview || saved.Project.Name != "Renamed" {
		t.Fatalf("updated Space: %d %s %v", detail.Code, detail.Body, err)
	}
}

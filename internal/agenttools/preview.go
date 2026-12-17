package agenttools

import (
	"context"
	"encoding/json"
)

// PreviewRequest asks Pantheon to publish a living Preview for the current Agent.
type PreviewRequest struct {
	Kind              string   `json:"kind"`
	Path              string   `json:"path,omitempty"`
	Files             []string `json:"files,omitempty"`
	Port              int      `json:"port,omitempty"`
	CaptureScreenshot *bool    `json:"capture_screenshot,omitempty"`
}

// PreviewResult reports the published Preview URL and capture metadata.
type PreviewResult struct {
	ID                   string `json:"id"`
	Kind                 string `json:"kind"`
	URL                  string `json:"url"`
	BlobHash             string `json:"blob_hash,omitempty"`
	TargetURL            string `json:"target_url,omitempty"`
	ScreenshotArtifactID string `json:"screenshot_artifact_id,omitempty"`
}

func (t *Toolset) preview(ctx context.Context, args PreviewRequest) (string, error) {
	res, err := t.opts.PublishPreview(ctx, args)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(res)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

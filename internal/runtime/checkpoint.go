package runtime

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"k8s.io/client-go/rest"
)

const (
	criuCheckpointTimeout  = 8 * time.Second
	maxCRIUCheckpointBytes = 128 << 20 // 128 MiB cap on kubelet checkpoint tar archive
)

// CRIUCheckpointResult captures the outcome of a kubelet CRIU container checkpoint attempt.
// When CRIU is unavailable or unsupported, Kind is "workspace" and FallbackReason explains why.
type CRIUCheckpointResult struct {
	Kind           string `json:"kind"`
	Data           []byte `json:"-"`
	NodeName       string `json:"node_name,omitempty"`
	FallbackReason string `json:"fallback_reason,omitempty"`
}

// TryKubeletCRIUCheckpoint attempts a Kubernetes kubelet CRIU container checkpoint via the
// API server node proxy endpoint:
//
//	POST /api/v1/nodes/{node}/proxy/checkpoint/{namespace}/{pod}/{container}
//
// On HTTP 200 with a non-empty checkpoint archive, it returns Kind="criu" with the raw bytes.
// On any unavailability, non-200 status, timeout, or missing configuration, it gracefully returns
// Kind="workspace" with FallbackReason and err==nil so callers always fall back cleanly to
// durable jj/workspace checkpointing.
func TryKubeletCRIUCheckpoint(ctx context.Context, restCfg *rest.Config, nodeName, namespace, podName, containerName string) (CRIUCheckpointResult, error) {
	node := strings.TrimSpace(nodeName)
	ns := strings.TrimSpace(namespace)
	pod := strings.TrimSpace(podName)
	container := strings.TrimSpace(containerName)

	if restCfg == nil || strings.TrimSpace(restCfg.Host) == "" {
		return CRIUCheckpointResult{
			Kind:           "workspace",
			NodeName:       node,
			FallbackReason: "kubernetes rest config not configured",
		}, nil
	}
	if node == "" || pod == "" {
		return CRIUCheckpointResult{
			Kind:           "workspace",
			NodeName:       node,
			FallbackReason: "node_name and pod_name are required for kubelet CRIU checkpoint",
		}, nil
	}
	if ns == "" {
		ns = "default"
	}
	if container == "" {
		container = "worker"
	}

	cfgCopy := rest.CopyConfig(restCfg)
	if cfgCopy.Timeout == 0 || cfgCopy.Timeout > criuCheckpointTimeout {
		cfgCopy.Timeout = criuCheckpointTimeout
	}
	client, err := rest.HTTPClientFor(cfgCopy)
	if err != nil {
		return CRIUCheckpointResult{
			Kind:           "workspace",
			NodeName:       node,
			FallbackReason: fmt.Sprintf("init kubernetes http client: %v", err),
		}, nil
	}

	if ctx == nil {
		ctx = context.Background()
	}
	tctx, cancel := context.WithTimeout(ctx, criuCheckpointTimeout)
	defer cancel()

	endpoint := fmt.Sprintf(
		"%s/api/v1/nodes/%s/proxy/checkpoint/%s/%s/%s",
		strings.TrimRight(strings.TrimSpace(cfgCopy.Host), "/"),
		url.PathEscape(node),
		url.PathEscape(ns),
		url.PathEscape(pod),
		url.PathEscape(container),
	)

	req, err := http.NewRequestWithContext(tctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return CRIUCheckpointResult{
			Kind:           "workspace",
			NodeName:       node,
			FallbackReason: fmt.Sprintf("build kubelet checkpoint request: %v", err),
		}, nil
	}

	resp, err := client.Do(req)
	if err != nil {
		return CRIUCheckpointResult{
			Kind:           "workspace",
			NodeName:       node,
			FallbackReason: fmt.Sprintf("kubelet CRIU checkpoint request failed: %v", err),
		}, nil
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxCRIUCheckpointBytes+1))
	if err != nil {
		return CRIUCheckpointResult{
			Kind:           "workspace",
			NodeName:       node,
			FallbackReason: fmt.Sprintf("read kubelet CRIU checkpoint body: %v", err),
		}, nil
	}
	if int64(len(body)) > maxCRIUCheckpointBytes {
		return CRIUCheckpointResult{
			Kind:           "workspace",
			NodeName:       node,
			FallbackReason: fmt.Sprintf("kubelet CRIU checkpoint exceeded %d bytes", maxCRIUCheckpointBytes),
		}, nil
	}
	if resp.StatusCode != http.StatusOK {
		detail := strings.TrimSpace(string(body))
		if len(detail) > 200 {
			detail = detail[:200]
		}
		reason := fmt.Sprintf("kubelet CRIU checkpoint returned HTTP %d", resp.StatusCode)
		if detail != "" {
			reason += ": " + detail
		}
		return CRIUCheckpointResult{
			Kind:           "workspace",
			NodeName:       node,
			FallbackReason: reason,
		}, nil
	}
	if len(body) == 0 {
		return CRIUCheckpointResult{
			Kind:           "workspace",
			NodeName:       node,
			FallbackReason: "kubelet CRIU checkpoint returned empty body",
		}, nil
	}

	return CRIUCheckpointResult{
		Kind:     "criu",
		Data:     body,
		NodeName: node,
	}, nil
}

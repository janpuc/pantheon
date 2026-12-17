package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
)

const (
	defaultAppsDomain = "apps.pantheon.janpuc.com"
	defaultRegistry   = "ghcr.io/janpuc"
	defaultAppPort    = 8080
	defaultHealthPath = "/healthz"
	liveDeployPath    = "deploy/pantheon-app"
	sharedAuthMWName  = "pantheon-oidc-passkey"
	appNamespace      = "pantheon-apps"
)

var validAppSlug = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,40}$`)

// MakeLiveInput configures one Spark-to-Live runtime template deployment.
type MakeLiveInput struct {
	SpaceID       string `json:"space_id"`
	Slug          string `json:"slug,omitempty"`
	AppsDomain    string `json:"apps_domain,omitempty"`
	Registry      string `json:"registry,omitempty"`
	Port          int    `json:"port,omitempty"`
	NeedsPostgres bool   `json:"needs_postgres,omitempty"`
	HealthPath    string `json:"health_path,omitempty"`
	DryRun        bool   `json:"dry_run,omitempty"`
}

// MakeLiveResult reports the rendered manifests, live URL, watcher, and stage transition.
type MakeLiveResult struct {
	SpaceID    string             `json:"space_id"`
	Slug       string             `json:"slug"`
	URL        string             `json:"url"`
	Image      string             `json:"image"`
	DeployPath string             `json:"deploy_path"`
	Manifests  map[string]string  `json:"manifests"`
	WatcherID  string             `json:"watcher_id,omitempty"`
	Commit     string             `json:"commit,omitempty"`
	Built      bool               `json:"built"`
	Verified   bool               `json:"verified"`
	DryRun     bool               `json:"dry_run"`
	Stage      brain.ProjectStage `json:"stage,omitempty"`
}

func appManifestBundle(slug, image, host, healthPath string, port int, needsPostgres bool) map[string]string {
	resources := []string{"deployment.yaml", "service.yaml", "httproute.yaml"}
	if needsPostgres {
		resources = append(resources, "database.yaml")
	}
	files := map[string]string{
		"deployment.yaml": fmt.Sprintf(`apiVersion: apps/v1
kind: Deployment
metadata:
  name: %s
  namespace: %s
  labels:
    app.kubernetes.io/name: %s
    app.kubernetes.io/managed-by: pantheon
spec:
  replicas: 1
  selector:
    matchLabels:
      app.kubernetes.io/name: %s
  template:
    metadata:
      labels:
        app.kubernetes.io/name: %s
    spec:
      automountServiceAccountToken: false
      securityContext:
        runAsNonRoot: true
        seccompProfile:
          type: RuntimeDefault
      containers:
        - name: app
          image: %s
          imagePullPolicy: IfNotPresent
          ports:
            - name: http
              containerPort: %d
              protocol: TCP
          env:
            - name: PORT
              value: "%d"
            - name: APP_SLUG
              value: %s
          readinessProbe:
            httpGet:
              path: %s
              port: http
            initialDelaySeconds: 5
            periodSeconds: 10
            timeoutSeconds: 3
          livenessProbe:
            httpGet:
              path: %s
              port: http
            initialDelaySeconds: 15
            periodSeconds: 20
            timeoutSeconds: 3
          securityContext:
            allowPrivilegeEscalation: false
            readOnlyRootFilesystem: true
            runAsNonRoot: true
            runAsUser: 10001
            runAsGroup: 10001
            capabilities:
              drop:
                - ALL
          resources:
            requests:
              cpu: 25m
              memory: 64Mi
            limits:
              cpu: 500m
              memory: 512Mi
`, slug, appNamespace, slug, slug, slug, image, port, port, slug, healthPath, healthPath),
		"service.yaml": fmt.Sprintf(`apiVersion: v1
kind: Service
metadata:
  name: %s
  namespace: %s
  labels:
    app.kubernetes.io/name: %s
    app.kubernetes.io/managed-by: pantheon
spec:
  selector:
    app.kubernetes.io/name: %s
  ports:
    - name: http
      port: 80
      targetPort: http
      protocol: TCP
`, slug, appNamespace, slug, slug),
		"httproute.yaml": fmt.Sprintf(`apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata:
  name: %s
  namespace: %s
  labels:
    app.kubernetes.io/name: %s
    app.kubernetes.io/managed-by: pantheon
  annotations:
    pantheon.io/auth: oidc-passkey
    pantheon.io/auth-middleware: %s
spec:
  parentRefs:
    - name: pantheon-gateway
      namespace: envoy-gateway-system
  hostnames:
    - %s
  rules:
    - matches:
        - path:
            type: PathPrefix
            value: /
      filters:
        - type: ExtensionRef
          extensionRef:
            group: gateway.envoyproxy.io
            kind: HTTPRouteFilter
            name: %s
      backendRefs:
        - name: %s
          port: 80
`, slug, appNamespace, slug, sharedAuthMWName, host, sharedAuthMWName, slug),
		"kustomization.yaml": fmt.Sprintf(`apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
namespace: %s
resources:
%s`, appNamespace, prefixLines(resources)),
		"flux-kustomization.yaml": fmt.Sprintf(`apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata:
  name: %s
  namespace: flux-system
spec:
  interval: 5m
  path: ./%s
  prune: true
  targetNamespace: %s
  sourceRef:
    kind: GitRepository
    name: pantheon
`, slug, liveDeployPath, appNamespace),
	}
	if needsPostgres {
		files["database.yaml"] = fmt.Sprintf(`apiVersion: postgresql.cnpg.io/v1
kind: Cluster
metadata:
  name: %s-db
  namespace: %s
  labels:
    app.kubernetes.io/name: %s
    app.kubernetes.io/managed-by: pantheon
spec:
  instances: 1
  storage:
    size: 5Gi
  bootstrap:
    initdb:
      database: %s
      owner: app
`, slug, appNamespace, slug, slug)
	}
	return files
}

func prefixLines(names []string) string {
	var b strings.Builder
	for _, name := range names {
		b.WriteString("  - ")
		b.WriteString(name)
		b.WriteByte('\n')
	}
	return b.String()
}

func normalizeLiveInput(in MakeLiveInput) (MakeLiveInput, error) {
	in.SpaceID = strings.TrimSpace(in.SpaceID)
	if in.SpaceID == "" {
		return in, fmt.Errorf("space_id is required")
	}
	if strings.TrimSpace(in.Slug) == "" {
		in.Slug = strings.ToLower(in.SpaceID)
	}
	in.Slug = strings.TrimSpace(in.Slug)
	if !validAppSlug.MatchString(in.Slug) {
		return in, fmt.Errorf("slug must match %s", validAppSlug.String())
	}
	in.AppsDomain = strings.Trim(strings.TrimSpace(in.AppsDomain), ".")
	if in.AppsDomain == "" {
		in.AppsDomain = defaultAppsDomain
	}
	in.Registry = strings.TrimRight(strings.TrimSpace(in.Registry), "/")
	if in.Registry == "" {
		in.Registry = defaultRegistry
	}
	if in.Port == 0 {
		in.Port = defaultAppPort
	}
	if in.Port < 1 || in.Port > 65535 {
		return in, fmt.Errorf("port must be between 1 and 65535")
	}
	in.HealthPath = strings.TrimSpace(in.HealthPath)
	if in.HealthPath == "" {
		in.HealthPath = defaultHealthPath
	}
	if !strings.HasPrefix(in.HealthPath, "/") {
		in.HealthPath = "/" + in.HealthPath
	}
	return in, nil
}

// MakeSpaceLive renders the standard Kubernetes and Flux app template, builds via BuildKit when configured,
// commits manifests into deploy/pantheon-app in the Space origin, verifies the URL, attaches a live watcher,
// and transitions the Space stage to live.
func (m *Manager) MakeSpaceLive(ctx context.Context, in MakeLiveInput) (*MakeLiveResult, error) {
	if m.Brain == nil || m.Brain.Store == nil {
		return nil, fmt.Errorf("brain store is not configured")
	}
	in, err := normalizeLiveInput(in)
	if err != nil {
		return nil, err
	}
	tag := "latest"
	if m.Forge != nil {
		if head, herr := m.Forge.HeadCommit(ctx, in.SpaceID); herr == nil && strings.TrimSpace(head) != "" {
			tag = strings.TrimSpace(head)[:min(12, len(strings.TrimSpace(head)))]
		}
	}
	image := in.Registry + "/" + in.Slug + ":" + tag
	host := in.Slug + "." + in.AppsDomain
	targetURL := "https://" + host
	manifests := appManifestBundle(in.Slug, image, host, in.HealthPath, in.Port, in.NeedsPostgres)
	result := &MakeLiveResult{
		SpaceID: in.SpaceID, Slug: in.Slug, URL: targetURL, Image: image,
		DeployPath: liveDeployPath, Manifests: manifests, DryRun: in.DryRun,
	}
	if in.DryRun {
		return result, nil
	}
	if _, err := m.Brain.Store.GetProject(ctx, in.SpaceID); err != nil {
		return nil, err
	}
	buildHost := strings.TrimSpace(m.BuildKitHost)
	if buildHost == "" {
		buildHost = strings.TrimSpace(os.Getenv("BUILDKIT_HOST"))
	}
	if buildHost != "" {
		if err := m.buildAppImage(ctx, in.SpaceID, image, buildHost); err != nil {
			return nil, err
		}
		result.Built = true
	}
	if m.Forge == nil {
		return nil, fmt.Errorf("Forge is not configured to commit app manifests")
	}
	files := make(map[string]string, len(manifests))
	for name, content := range manifests {
		files[liveDeployPath+"/"+name] = content
	}
	change, err := m.Forge.SyncChange(ctx, &brain.ForgeChange{
		SpaceID: in.SpaceID, Title: "Make " + in.Slug + " live", Summary: "Commit standard Pantheon app runtime manifests for " + targetURL,
		Status: brain.ForgeStatusReady, Files: files,
	})
	if err != nil {
		return nil, err
	}
	landed, err := m.Forge.LandChange(ctx, change.ID)
	if err != nil {
		return nil, err
	}
	result.Commit = firstNonEmpty(landed.Change.PostLandOpID, landed.Change.CommitID)

	verification, verr := m.runLiveCheck(ctx, brain.LiveCheck{Kind: "http", Target: targetURL, TimeoutSec: 30}, "")
	if verr != nil || !verification.Healthy {
		detail := firstNonEmpty(verification.Detail, "live check failed")
		if verr != nil {
			detail = verr.Error()
		}
		return result, fmt.Errorf("live verification failed for %s: %s", targetURL, detail)
	}
	result.Verified = true

	watcherConfig, _ := json.Marshal(map[string]any{"url": targetURL, "target": targetURL, "slug": in.Slug})
	watcher := &brain.Watcher{
		ID: "live-" + in.Slug, SpaceID: in.SpaceID, Kind: "live", Config: watcherConfig,
		EverySec: 300, Enabled: true, MaxAttempts: 2,
	}
	if err := m.Brain.Store.UpsertWatcher(ctx, watcher); err != nil {
		return result, err
	}
	result.WatcherID = watcher.ID

	project, err := m.Brain.Store.GetProject(ctx, in.SpaceID)
	if err != nil {
		return result, err
	}
	now := time.Now().UTC()
	project.Stage = brain.StageLive
	project.StageLabel = "Live"
	project.LastTouchedAt, project.UpdatedAt = now, now
	eventData, err := json.Marshal(map[string]any{
		"space_id": in.SpaceID, "stage": string(brain.StageLive), "stage_label": "Live",
		"project": project, "slug": in.Slug, "url": targetURL, "image": image,
		"deploy_path": liveDeployPath, "watcher_id": watcher.ID, "commit": result.Commit,
	})
	if err != nil {
		return result, err
	}
	if _, err := m.Brain.Store.UpsertProjectWithOrderedEvents(ctx, project, []brain.OrderedEventInput{{
		SpaceID: in.SpaceID, Kind: brain.EventSpaceStage, Data: eventData,
	}}); err != nil {
		return result, err
	}
	result.Stage = brain.StageLive
	m.emit("STATE_DELTA", map[string]any{"entity": "spaces", "space_id": in.SpaceID, "stage": string(brain.StageLive)})
	return result, nil
}

func (m *Manager) buildAppImage(ctx context.Context, spaceID, image, buildHost string) error {
	if m.Forge == nil {
		return fmt.Errorf("Forge is not configured to build app image")
	}
	files, err := m.Forge.ReadHeadFiles(ctx, spaceID)
	if err != nil {
		return err
	}
	if _, ok := files["Dockerfile"]; !ok {
		return fmt.Errorf("Space %s has no Dockerfile for the BuildKit app build", spaceID)
	}
	dir, err := os.MkdirTemp("", "pantheon-buildkit-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := materializeRuleFiles(dir, files); err != nil {
		return err
	}
	args := []string{
		"build", "--frontend", "dockerfile",
		"--local", "context=" + dir, "--local", "dockerfile=" + dir,
		"--opt", "filename=Dockerfile",
		"--output", "type=image,name=" + image + ",push=true",
	}
	cmd := exec.CommandContext(ctx, "buildctl", args...)
	cmd.Env = append(os.Environ(), "BUILDKIT_HOST="+buildHost)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("BuildKit build failed: %w: %s", err, truncateWatcherDetail(string(out), 400))
	}
	return nil
}

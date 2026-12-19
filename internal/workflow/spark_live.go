package workflow

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/auth"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/forge"
	"github.com/janpuc/pantheon/internal/redact"
	"k8s.io/client-go/dynamic"
)

const (
	liveDeployPath       = "deploy/pantheon-app"
	liveAppBuildGuidance = "Web apps listen on $PORT (default 8080) and keep data under $DATA_DIR when set."
	liveDeployTimeout    = 8 * time.Minute
)

var liveManifestFiles = []string{"pvc.yaml", "service.yaml", "deployment.yaml", "httproute.yaml"}

var errLiveStack = errors.New("no runnable app at the repository root: add go.mod for a Go main package, package.json with an npm start command, or index.html for a static site")

type LiveAppsConfig struct {
	Enabled          bool
	Namespace        string
	AppsDomain       string
	GatewayName      string
	GatewayNamespace string
	// GatewaySectionName pins the HTTPRoute to one Gateway listener when set.
	GatewaySectionName string
	StorageClass       string
	StorageSize        string
	GitBaseURL         string
	Client             dynamic.Interface
	Credentials        *auth.DeployCredentials

	httpClient  *http.Client
	waitTimeout time.Duration
	// settleWindow is how long the in-cluster check keeps trying while the Service catches up
	// with a pod that just became ready. settleEvery is the pause between tries.
	settleWindow, settleEvery time.Duration
}

func (c LiveAppsConfig) withDefaults() LiveAppsConfig {
	c.Namespace = firstNonEmpty(c.Namespace, "pantheon-apps")
	c.GatewayName = firstNonEmpty(c.GatewayName, "envoy-internal")
	c.GatewayNamespace = firstNonEmpty(c.GatewayNamespace, "network")
	c.StorageSize = firstNonEmpty(c.StorageSize, "1Gi")
	if c.waitTimeout == 0 {
		c.waitTimeout = 6 * time.Minute
	}
	if c.settleWindow == 0 {
		c.settleWindow = 45 * time.Second
	}
	if c.settleEvery == 0 {
		c.settleEvery = time.Second
	}
	if c.httpClient == nil {
		c.httpClient = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return c
}

type MakeLiveInput struct {
	SpaceID string           `json:"space_id"`
	Slug    string           `json:"slug,omitempty"`
	DryRun  bool             `json:"dry_run,omitempty"`
	Origin  *brain.RunOrigin `json:"-"`

	redeployOnly bool
}

type MakeLiveResult struct {
	SpaceID string             `json:"space_id"`
	Stage   brain.ProjectStage `json:"stage"`
	URL     string             `json:"url"`
	Warning string             `json:"warning"`

	Slug         string            `json:"-"`
	Image        string            `json:"-"`
	DeployPath   string            `json:"-"`
	Manifests    map[string]string `json:"-"`
	WatcherID    string            `json:"-"`
	Commit       string            `json:"-"`
	SourceCommit string            `json:"-"`
	Built        bool              `json:"-"`
	Verified     bool              `json:"-"`
	DryRun       bool              `json:"-"`
}

type liveSource struct {
	// head is the landed main commit. commit is the source the app runs, which
	// stays at the recorded commit when only the deploy manifests changed since.
	head     string
	commit   string
	stack    string
	command  []string
	build    string
	workDir  string
	obsolete []string
	recorded map[string]string
}

func (m *Manager) detectLiveSource(ctx context.Context, spaceID string) (liveSource, error) {
	if m.Forge == nil {
		return liveSource{}, errors.New("Forge is not configured")
	}
	commit, err := m.Forge.HeadCommit(ctx, spaceID)
	if err != nil {
		if path, pathErr := m.Forge.RepoPath(spaceID); pathErr == nil {
			if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) {
				return liveSource{}, errLiveStack
			}
		}
		return liveSource{}, err
	}
	paths := []string{"go.mod", "package.json", "package-lock.json", "npm-shrinkwrap.json", "server.js", "index.html"}
	legacy := []string{liveDeployPath + "/database.yaml", liveDeployPath + "/flux-kustomization.yaml", liveDeployPath + "/kustomization.yaml"}
	limits := make(map[string]int64)
	for _, path := range append(paths, legacy...) {
		limits[path] = 1
	}
	limits["package.json"] = 256 << 10
	for _, name := range liveManifestFiles {
		limits[liveDeployPath+"/"+name] = 256 << 10
	}
	files, err := m.Forge.ReadCommitPreviews(ctx, spaceID, commit, limits)
	if err != nil {
		return liveSource{}, err
	}
	source := liveSource{head: commit, commit: commit, workDir: "/app", recorded: make(map[string]string)}
	for _, name := range liveManifestFiles {
		if content, ok := files[liveDeployPath+"/"+name]; ok {
			source.recorded[name] = content
		}
	}
	// A previous make-live recorded its source commit. Reuse it when nothing
	// outside the deploy manifests changed so a repeat is not a new rollout.
	if previous := recordedLiveCommit(source.recorded["deployment.yaml"]); previous != "" && previous != commit {
		if same, err := m.Forge.TreesEqualOutside(ctx, spaceID, previous, commit, liveDeployPath); err == nil && same {
			source.commit = previous
		}
	}
	for _, path := range legacy {
		if _, ok := files[path]; ok {
			source.obsolete = append(source.obsolete, path)
		}
	}
	switch {
	case hasLiveFile(files, "go.mod"):
		// go build . on a library writes an archive, and the pod would crash loop.
		if ok, err := m.rootIsGoMain(ctx, spaceID, commit); err != nil {
			return liveSource{}, err
		} else if !ok {
			return liveSource{}, fmt.Errorf("%w: the Go module root is a library, not a main package", errLiveStack)
		}
		source.stack = "go"
		source.build = "mkdir -p /app/.bin\ngo build -o /app/.bin/app ."
		source.command = []string{"/app/.bin/app"}
		source.workDir = "/data"
	case hasLiveFile(files, "package.json"):
		var pkg struct{ Scripts map[string]string }
		if err := json.Unmarshal([]byte(files["package.json"]), &pkg); err != nil {
			return liveSource{}, fmt.Errorf("%w: package.json must be valid JSON", errLiveStack)
		}
		if strings.TrimSpace(pkg.Scripts["start"]) == "" && !hasLiveFile(files, "server.js") {
			return liveSource{}, fmt.Errorf("%w: package.json needs a start script or server.js", errLiveStack)
		}
		source.stack = "node"
		source.build = "npm install"
		if hasLiveFile(files, "package-lock.json") || hasLiveFile(files, "npm-shrinkwrap.json") {
			source.build = "npm ci"
		}
		if strings.TrimSpace(pkg.Scripts["build"]) != "" {
			source.build += "\nnpm run build"
		}
		source.command = []string{"npm", "start"}
	case hasLiveFile(files, "index.html"):
		source.stack = "static"
		source.build = "find /app -type l -delete"
		source.command = []string{"sh", "-ec", `exec python3 -m http.server "$PORT"`}
	default:
		return liveSource{}, errLiveStack
	}
	return source, nil
}

// rootIsGoMain reports whether a non-test Go file at the repository root declares package main.
func (m *Manager) rootIsGoMain(ctx context.Context, spaceID, commit string) (bool, error) {
	tracked, err := m.Forge.ListCommitFiles(ctx, spaceID, commit)
	if err != nil {
		return false, err
	}
	limits := make(map[string]int64)
	for _, f := range tracked {
		if f.Size >= 0 && !strings.Contains(f.Path, "/") && strings.HasSuffix(f.Path, ".go") && !strings.HasSuffix(f.Path, "_test.go") && len(limits) < 64 {
			limits[f.Path] = 16 << 10
		}
	}
	if len(limits) == 0 {
		return false, nil
	}
	sources, err := m.Forge.ReadCommitPreviews(ctx, spaceID, commit, limits)
	if err != nil {
		return false, err
	}
	for _, src := range sources {
		if goPackageMain.MatchString(src) {
			return true, nil
		}
	}
	return false, nil
}

var goPackageMain = regexp.MustCompile(`(?m)^package main\b`)

func hasLiveFile(files map[string]string, name string) bool {
	_, ok := files[name]
	return ok
}

// MakeSpaceLive deploys the current landed source and records the manifests in Forge.
// It runs detached from the caller with its own bound so a client disconnect
// cannot strand an app between the manifest commit and the live stage.
func (m *Manager) MakeSpaceLive(ctx context.Context, in MakeLiveInput) (*MakeLiveResult, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), liveDeployTimeout)
	defer cancel()
	in.SpaceID = strings.TrimSpace(in.SpaceID)
	if !forge.ValidSpaceID(in.SpaceID) {
		return nil, errors.New("a valid space_id is required")
	}
	if !in.DryRun && !m.LiveApps.Enabled {
		return nil, errors.New("live apps are disabled")
	}
	if !in.DryRun {
		unlock, err := m.lockLiveDeploy(ctx, in.SpaceID)
		if err != nil {
			return nil, err
		}
		defer unlock()
	}
	project, err := m.Brain.Store.GetProject(ctx, in.SpaceID)
	if err != nil {
		return nil, err
	}
	if in.redeployOnly && project.LiveURL == "" {
		return &MakeLiveResult{SpaceID: project.ID, Stage: project.Stage}, nil
	}
	in.Slug = firstNonEmpty(strings.TrimSpace(in.Slug), liveAppSlug(project))
	if !validAppSlug.MatchString(in.Slug) {
		return nil, fmt.Errorf("slug must match %s", validAppSlug)
	}
	source, err := m.detectLiveSource(ctx, in.SpaceID)
	if err != nil {
		return nil, err
	}
	cfg := m.LiveApps.withDefaults()
	objects, result, err := renderLiveApp(cfg, in, m.WorkerImage, source)
	if err != nil {
		return nil, err
	}
	result.Stage = project.Stage
	if in.DryRun {
		return result, nil
	}
	if cfg.Client == nil || cfg.Credentials == nil {
		return nil, errors.New("live apps require a Kubernetes client and deploy credentials")
	}

	result.Commit = source.head
	if !reflect.DeepEqual(result.Manifests, source.recorded) || len(source.obsolete) > 0 {
		files := make(map[string]string, len(result.Manifests))
		for name, content := range result.Manifests {
			files[liveDeployPath+"/"+name] = content
		}
		change, err := m.Forge.SyncChange(ctx, &brain.ForgeChange{
			SpaceID: in.SpaceID, Title: "Make " + in.Slug + " live", Summary: "Record live app manifests for " + result.URL,
			Status: brain.ForgeStatusReady, Files: files, DeletedFiles: source.obsolete, ParentIDs: []string{source.head},
		})
		if err != nil {
			return result, err
		}
		landed, err := m.Forge.AutoLandChange(ctx, change.ID, "", "")
		if err != nil {
			return result, err
		}
		result.Commit = firstNonEmpty(landed.Change.PostLandOpID, landed.Change.CommitID)
	}

	generation, err := cfg.applyLiveApp(ctx, in, objects)
	if err != nil {
		return result, err
	}
	if err := cfg.waitForLiveDeployment(ctx, in.Slug, generation); err != nil {
		return result, err
	}
	result.Built = source.stack != "static"
	if err := cfg.checkLiveURLSettled(ctx, fmt.Sprintf("http://%s.%s.svc.cluster.local/", in.Slug, cfg.Namespace), 500); err != nil {
		return result, fmt.Errorf("in-cluster verification failed: %w", err)
	}
	result.Verified = true
	if err := cfg.checkLiveURL(ctx, result.URL, 400); err != nil {
		result.Warning = "Public URL verification failed: " + err.Error()
	}

	watchData, _ := json.Marshal(watcherConfig{URL: result.URL, Target: result.URL, Commit: source.commit})
	watcher := &brain.Watcher{
		ID: liveWatcherID(cfg.Namespace, in.Slug), SpaceID: in.SpaceID, Kind: "live", Config: watchData,
		EverySec: defaultWatcherEverySec, Enabled: true, MaxAttempts: 2,
	}
	nextCheck := nextWatcherTime(*watcher, time.Now())
	watcher.NextAt = &nextCheck
	if err := m.Brain.Store.UpsertWatcher(ctx, watcher); err != nil {
		return result, err
	}
	result.WatcherID = watcher.ID
	if err := m.setLiveAppStage(ctx, in.SpaceID, brain.StageLive, map[string]any{
		"slug": in.Slug, "url": result.URL, "image": result.Image, "warning": result.Warning,
		"deploy_path": liveDeployPath, "watcher_id": watcher.ID, "commit": result.Commit, "source_commit": source.commit,
	}, in.Origin); err != nil {
		return result, err
	}
	result.Stage = brain.StageLive
	return result, nil
}

const liveWatcherPrefix = "live-app-"

func liveWatcherID(namespace, slug string) string { return liveWatcherPrefix + namespace + "." + slug }

func liveAppSlug(project *brain.Project) string {
	if u, err := url.Parse(project.LiveURL); err == nil && u.Hostname() != "" {
		slug, _, _ := strings.Cut(u.Hostname(), ".")
		return slug
	}
	return strings.ToLower(project.ID)
}

func (m *Manager) lockLiveDeploy(ctx context.Context, spaceID string) (func(), error) {
	entry, _ := m.liveDeploys.LoadOrStore(spaceID, make(chan struct{}, 1))
	lock := entry.(chan struct{})
	select {
	case lock <- struct{}{}:
		return func() { <-lock }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (m *Manager) setLiveAppStage(ctx context.Context, spaceID string, stage brain.ProjectStage, data map[string]any, origin *brain.RunOrigin) error {
	project, err := m.Brain.Store.GetProject(ctx, spaceID)
	if err != nil {
		return err
	}
	project.Stage = stage
	project.LastTouchedAt = time.Now().UTC()
	project.UpdatedAt = project.LastTouchedAt
	project.LiveURL, _ = data["url"].(string)
	project.StageLabel = "Building"
	if project.LiveURL != "" {
		project.StageLabel = "Live"
	}
	data["space_id"], data["stage"], data["stage_label"], data["project"] = spaceID, stage, project.StageLabel, project
	data["url"] = project.LiveURL
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if err := m.Brain.Store.SaveLiveApp(ctx, project, brain.OrderedEventInput{
		SpaceID: spaceID, Kind: brain.EventSpaceStage, Data: raw,
	}, origin); err != nil {
		return err
	}
	m.emit("STATE_DELTA", map[string]any{"entity": "spaces", "space_id": spaceID, "stage": stage, "url": data["url"], "warning": data["warning"]})
	return nil
}

// RemoveSpaceLive deletes the app resources, including their data claims.
func (m *Manager) RemoveSpaceLive(ctx context.Context, spaceID string) error {
	return m.removeSpaceLive(ctx, spaceID, false)
}

func (m *Manager) removeSpaceLive(ctx context.Context, spaceID string, failedFirstDeploy bool) error {
	cfg := m.LiveApps.withDefaults()
	if !cfg.Enabled {
		return nil
	}
	unlock, err := m.lockLiveDeploy(ctx, spaceID)
	if err != nil {
		return err
	}
	defer unlock()
	project, err := m.Brain.Store.GetProject(ctx, spaceID)
	if err != nil {
		return err
	}
	if failedFirstDeploy && project.LiveURL != "" {
		return errors.New("the app is now live")
	}
	if err := cfg.deleteLiveApp(ctx, spaceID); err != nil {
		return err
	}
	watchers, err := m.Brain.Store.ListWatchers(ctx, spaceID)
	if err != nil {
		return err
	}
	for _, watcher := range watchers {
		if watcher.Kind == "live" && strings.HasPrefix(watcher.ID, liveWatcherPrefix) {
			if err := m.Brain.Store.DeleteWatcher(ctx, watcher.ID); err != nil {
				return err
			}
		}
	}
	if project.LiveURL != "" {
		return m.setLiveAppStage(ctx, spaceID, brain.StageBuilding, map[string]any{}, nil)
	}
	return nil
}

func (m *Manager) isLiveSparkBuild(ctx context.Context, in RunInput) bool {
	if !m.LiveApps.Enabled || m.Forge == nil || in.TaskID == "" || in.RaceArm {
		return false
	}
	task, err := m.Brain.Store.GetTask(ctx, in.TaskID)
	return err == nil && task.Kind == brain.TaskKindSpark && task.ProjectID == in.ProjectID
}

// The older journal placed this step only on runs with tasks. New runs reserve
// the same slot regardless of deployment eligibility, which can change after landing.
func (m *Manager) sparkToLiveStep(in RunInput, step stepRunner) error {
	if in.JournalVersion < sparkLiveJournalVersion || (in.JournalVersion < liveIntentJournalVersion && in.TaskID == "") {
		return nil
	}
	_, err := step("spark_to_live", func(sctx context.Context) ([]byte, error) {
		return nil, m.deployLandedRun(sctx, in)
	})
	return err
}

var errLiveAwaitingLand = errors.New("the change is waiting to land before going live")

func (m *Manager) deployLandedRun(ctx context.Context, in RunInput) error {
	if (!m.LiveApps.Enabled && !in.Live) || m.Forge == nil || in.RaceArm {
		return nil
	}
	project, err := m.Brain.Store.GetProject(ctx, in.ProjectID)
	if err != nil {
		return err
	}
	spark := m.isLiveSparkBuild(ctx, in)
	if !spark && (in.JournalVersion < liveIntentJournalVersion || (!in.Live && project.LiveURL == "")) {
		return nil
	}
	if spark && project.LiveURL == "" {
		if err := m.Brain.Store.UpdateProjectStage(ctx, in.ProjectID, brain.StageShipping, ""); err != nil {
			return err
		}
	}
	change, err := m.Brain.Store.GetForgeChangeByRun(ctx, in.RunID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	switch change.Status {
	case brain.ForgeStatusLanded:
	case brain.ForgeStatusReady, brain.ForgeStatusGate, brain.ForgeStatusConflict, brain.ForgeStatusFrozen:
		if in.Live {
			return errLiveAwaitingLand
		}
		return nil
	default:
		return nil
	}
	if spark && !in.Live && project.LiveURL == "" {
		if _, err := m.detectLiveSource(ctx, in.ProjectID); errors.Is(err, errLiveStack) {
			return nil
		}
	}
	steps, err := m.Brain.Store.ListRunSteps(ctx, in.RunID)
	if err != nil {
		return err
	}
	seq := 1
	for _, st := range steps {
		if st.StepName == "spark_to_live" {
			if st.Status == "done" {
				return nil
			}
			seq = st.Seq
			break
		}
		seq = max(seq, st.Seq+1)
	}
	step := m.beginVisibleStep(ctx, in.RunID, in.ProjectID, seq, "spark_to_live", "deploy", in.Role, in.Model, in.RouteReason, "Deploying the landed build")
	result, err := m.MakeSpaceLive(ctx, MakeLiveInput{
		SpaceID: in.ProjectID, Origin: in.Origin,
		redeployOnly: !in.Live && !spark,
	})
	summary := "Could not go live: "
	switch {
	case err != nil:
		summary += redact.RedactText(err.Error())
		// A first deploy that never became healthy would keep crash looping in the
		// cluster. Remove it. An app that was live before keeps running for a retry.
		if m.LiveApps.Enabled && project.LiveURL == "" {
			if rmErr := m.removeSpaceLive(ctx, in.ProjectID, true); rmErr == nil {
				summary += ". The failed app was removed from the cluster"
			}
		}
	case result.Warning != "":
		summary = "Live at " + result.URL + ". " + result.Warning
	default:
		summary = "Live at " + result.URL
	}
	m.finishVisibleStep(ctx, step, err == nil, summary, nil, "", "", 0)
	m.emit("STATE_DELTA", map[string]any{"entity": "runs", "run_id": in.RunID, "space_id": in.ProjectID, "summary": summary})
	return nil
}

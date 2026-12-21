package brain

import (
	"crypto/rand"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"
)

var (
	ulidMu      sync.Mutex
	ulidEntropy = ulid.Monotonic(rand.Reader, 0)
)

// NewID generates a strictly monotonic sortable ULID string.
func NewID() string {
	ulidMu.Lock()
	defer ulidMu.Unlock()
	return ulid.MustNew(ulid.Timestamp(time.Now().UTC()), ulidEntropy).String()
}

// ProjectStage is the Space lifecycle across Stream and Forge: idea, building, live, or parked.
type ProjectStage string

const (
	StageIdea     ProjectStage = "idea"     // A Space with no build underway.
	StageBuilding ProjectStage = "building" // A Space being implemented.
	StageLive     ProjectStage = "live"     // A Space with a working result.
	StageParked   ProjectStage = "parked"   // A Space set aside for later.

	StageSpark       = StageIdea
	StageShaping     = StageIdea
	StageShipping    = StageLive
	StageMaintaining = StageLive
	StageArchived    = StageParked
)

func normalizeProjectStage(s ProjectStage) ProjectStage {
	switch strings.ToLower(strings.TrimSpace(string(s))) {
	case "idea", "spark", "shaping":
		return StageIdea
	case "building":
		return StageBuilding
	case "live", "shipping", "maintaining":
		return StageLive
	case "parked", "archived":
		return StageParked
	}
	return ""
}

func ValidStage(s ProjectStage) bool { return normalizeProjectStage(s) != "" }

func setProjectStage(p *Project, stage ProjectStage) {
	p.Stage = normalizeProjectStage(stage)
	if p.Stage == "" {
		p.Stage = StageIdea
	}
	label := string(p.Stage)
	p.StageLabel = strings.ToUpper(label[:1]) + label[1:]
	// A working result is Built. Only a deployed app with a URL is labeled Live.
	if p.Stage != StageLive {
		p.LiveURL = ""
	} else if p.LiveURL == "" {
		p.StageLabel = "Built"
	}
}

type SensorSpec struct {
	Name    string   `json:"name"`
	Command []string `json:"command"`
	Workdir string   `json:"workdir,omitempty"`
	Timeout int      `json:"timeout_sec,omitempty"`
}

type ProjectRepo struct {
	Name          string `json:"name"`
	URL           string `json:"url"`
	DefaultBranch string `json:"default_branch,omitempty"`
	Role          string `json:"role,omitempty"`
}

// NormalizeRepoAlias derives a clean filesystem-safe directory alias for a ProjectRepo.
func NormalizeRepoAlias(name, rawURL string) string {
	s := strings.TrimSpace(name)
	if s == "" {
		u := strings.TrimSpace(rawURL)
		u = strings.TrimSuffix(u, "/")
		u = strings.TrimSuffix(u, ".git")
		if idx := strings.LastIndexAny(u, "/:"); idx >= 0 && idx+1 < len(u) {
			s = u[idx+1:]
		} else {
			s = u
		}
	}
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-.")
	if out == "" || strings.Contains(out, "..") {
		return "repo"
	}
	return out
}

// GitIdentity configures the Git commit author and committer for a Space or server default.
type GitIdentity struct {
	Mode           string `json:"mode,omitempty" yaml:"mode,omitempty"` // default | app | custom
	AuthorName     string `json:"author_name,omitempty" yaml:"authorName,omitempty"`
	AuthorEmail    string `json:"author_email,omitempty" yaml:"authorEmail,omitempty"`
	CommitterName  string `json:"committer_name,omitempty" yaml:"committerName,omitempty"`
	CommitterEmail string `json:"committer_email,omitempty" yaml:"committerEmail,omitempty"`
}

type ProjectManifest struct {
	Repos               []ProjectRepo `json:"repos,omitempty"`
	Sensors             []SensorSpec  `json:"sensors,omitempty"`
	AllowedMCP          []string      `json:"allowed_mcp,omitempty"`
	AllowedMCPRoutes    []string      `json:"allowed_mcp_routes,omitempty"`
	MCPRoutesConfigured bool          `json:"mcp_routes_configured,omitempty"`
	AllowedForkTargets  []string      `json:"allowed_fork_targets,omitempty"`
	DefaultEngine       string        `json:"default_engine,omitempty"`
	DefaultModel        string        `json:"default_model,omitempty"`
	WorkerImage         string        `json:"worker_image,omitempty"`
	Toolchains          []string      `json:"toolchains,omitempty"`
	GitIdentity         *GitIdentity  `json:"git_identity,omitempty"`
}

// NormalizeMCPRouteName canonicalizes an MCP route or server name for allowlist checks.
func NormalizeMCPRouteName(route string) string {
	r := strings.ToLower(strings.TrimSpace(route))
	r = strings.TrimPrefix(r, "/mcp/")
	r = strings.TrimPrefix(r, "/")
	r = strings.ReplaceAll(r, "_", "-")
	return r
}

// AllowsMCPRoute reports whether route is permitted in this Space. Spaces without an
// explicit MCP route configuration allow every connected route. Configured Spaces allow
// only listed routes, so an empty list denies all external MCP routes.
func (m ProjectManifest) AllowsMCPRoute(route string) bool {
	if !m.MCPRoutesConfigured {
		return true
	}
	target := NormalizeMCPRouteName(route)
	if target == "" {
		return false
	}
	for _, allowed := range m.AllowedMCPRoutes {
		if NormalizeMCPRouteName(allowed) == target {
			return true
		}
	}
	return false
}

// AllowsForkTarget reports whether this Space explicitly delegates cross-Space forks into targetSpace.
func (m ProjectManifest) AllowsForkTarget(targetSpace string) bool {
	target := NormalizeMCPRouteName(targetSpace)
	if target == "" {
		return false
	}
	for _, allowed := range m.AllowedForkTargets {
		if NormalizeMCPRouteName(allowed) == target {
			return true
		}
	}
	return false
}

// IntersectMCPRoutes returns the effective route policy shared by both manifests.
// An unconfigured manifest allows every route, so it defers to the configured manifest.
// Configured manifests allow only the normalized intersection of their route lists.
func (m ProjectManifest) IntersectMCPRoutes(other ProjectManifest) ProjectManifest {
	out := ProjectManifest{}
	switch {
	case !m.MCPRoutesConfigured && !other.MCPRoutesConfigured:
		return out
	case !m.MCPRoutesConfigured:
		out.MCPRoutesConfigured = true
		out.AllowedMCPRoutes = CleanMCPRoutes(other.AllowedMCPRoutes)
		return out
	case !other.MCPRoutesConfigured:
		out.MCPRoutesConfigured = true
		out.AllowedMCPRoutes = CleanMCPRoutes(m.AllowedMCPRoutes)
		return out
	default:
		out.MCPRoutesConfigured = true
		allowed := make(map[string]bool, len(other.AllowedMCPRoutes))
		for _, route := range other.AllowedMCPRoutes {
			allowed[NormalizeMCPRouteName(route)] = true
		}
		for _, route := range m.AllowedMCPRoutes {
			if allowed[NormalizeMCPRouteName(route)] {
				out.AllowedMCPRoutes = append(out.AllowedMCPRoutes, route)
			}
		}
		out.AllowedMCPRoutes = CleanMCPRoutes(out.AllowedMCPRoutes)
		return out
	}
}

// CleanMCPRoutes trims, deduplicates and sorts configured MCP route names while keeping aliases
// normalized so route checks stay deterministic across API writes.
func CleanMCPRoutes(routes []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(routes))
	for _, route := range routes {
		trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(route), "/mcp/"), "/"))
		if trimmed == "" {
			continue
		}
		key := NormalizeMCPRouteName(trimmed)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, trimmed)
	}
	return out
}

type ProjectResume struct {
	CurrentState         string    `json:"current_state"`
	LastVerifiedArtifact string    `json:"last_verified_artifact,omitempty"`
	NextSuggestedAction  string    `json:"next_suggested_action"`
	UpdatedAt            time.Time `json:"updated_at"`
}

type DeliveryMode string

const (
	DeliveryAuto    DeliveryMode = "auto"
	DeliveryReview  DeliveryMode = "review"
	DeliveryManual  DeliveryMode = "manual"
	DeliveryLand    DeliveryMode = "land"
	DeliveryPublish DeliveryMode = "publish"
	DeliveryDeploy  DeliveryMode = "deploy"
)

// Valid reports whether d names a supported Space delivery mode or a legacy alias.
func (d DeliveryMode) Valid() bool {
	switch DeliveryMode(strings.ToLower(strings.TrimSpace(string(d)))) {
	case DeliveryAuto, DeliveryReview, DeliveryManual, DeliveryLand, DeliveryPublish, DeliveryDeploy:
		return true
	}
	return false
}

// Effective resolves legacy aliases into the explicit delivery modes.
// auto and empty resolve to land for every Space: verified work commits straight onto
// the Space's main branch without stopping for approval and without auto-pushing to GitHub.
// Only explicit publish or deploy auto-pushes to the remote.
func (d DeliveryMode) Effective(_ bool) DeliveryMode {
	switch DeliveryMode(strings.ToLower(strings.TrimSpace(string(d)))) {
	case DeliveryManual, DeliveryReview:
		return DeliveryManual
	case DeliveryLand, DeliveryAuto, "":
		return DeliveryLand
	case DeliveryPublish:
		return DeliveryPublish
	case DeliveryDeploy:
		return DeliveryDeploy
	}
	return DeliveryLand
}

// LiveCheck declares the revision-bound health probe for a Space's deploy step.
type LiveCheck struct {
	Kind       string `json:"kind"`
	Target     string `json:"target"`
	TimeoutSec int    `json:"timeout_sec,omitempty"`
}

// Valid reports whether the live check names a supported probe and target.
func (c LiveCheck) Valid() bool {
	switch strings.ToLower(strings.TrimSpace(c.Kind)) {
	case "http", "flux", "ci", "release", "command":
		return strings.TrimSpace(c.Target) != ""
	}
	return false
}

type Project struct {
	Delivery             DeliveryMode    `json:"delivery"`
	ID                   string          `json:"id"`
	Name                 string          `json:"name"`
	Stage                ProjectStage    `json:"stage"`
	StageLabel           string          `json:"stage_label"`
	LiveURL              string          `json:"live_url"`
	RepoURL              string          `json:"repo_url,omitempty"`
	DefaultBranch        string          `json:"default_branch"`
	Manifest             ProjectManifest `json:"manifest"`
	DeliveryExcludePaths []string        `json:"delivery_exclude_paths,omitempty"`
	LiveCheck            *LiveCheck      `json:"live_check,omitempty"`
	Resume               *ProjectResume  `json:"resume,omitempty"`
	WakeCondition        string          `json:"wake_condition,omitempty"`
	LastTouchedAt        time.Time       `json:"last_touched_at"`
	CreatedAt            time.Time       `json:"created_at"`
	UpdatedAt            time.Time       `json:"updated_at"`
}

// MirrorURL returns the configured primary repository for this Space.
func (p Project) MirrorURL() string {
	if p.RepoURL != "" || len(p.Manifest.Repos) == 0 {
		return p.RepoURL
	}
	return p.Manifest.Repos[0].URL
}

type TaskKind string

const (
	TaskKindWork        TaskKind = "work"
	TaskKindSpark       TaskKind = "spark"
	TaskKindHumanGate   TaskKind = "human_gate"
	TaskKindChallenger  TaskKind = "challenger"
	TaskKindRetro       TaskKind = "retro"
	TaskKindMaintenance TaskKind = "maintenance"
)

type TaskStatus string

const (
	TaskStatusReady        TaskStatus = "ready"
	TaskStatusClaimed      TaskStatus = "claimed"
	TaskStatusBlocked      TaskStatus = "blocked"
	TaskStatusWaitingHuman TaskStatus = "waiting_human"
	TaskStatusDone         TaskStatus = "done"
	TaskStatusCancelled    TaskStatus = "cancelled"
)

type CardOption struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	Style       string `json:"style,omitempty"`
}

type SensorVerdict struct {
	Name       string    `json:"name"`
	Passed     bool      `json:"passed"`
	ExitCode   int       `json:"exit_code"`
	DurationMs int64     `json:"duration_ms"`
	Output     string    `json:"output,omitempty"`
	Status     string    `json:"status,omitempty"`
	Reason     string    `json:"reason,omitempty"`
	PassCount  *int      `json:"pass_count,omitempty"`
	TotalCount *int      `json:"total_count,omitempty"`
	StartedAt  time.Time `json:"-"`
}

type AuditReport struct {
	Model       string    `json:"model"`
	Role        string    `json:"role"`
	RouteReason string    `json:"route_reason,omitempty"`
	Summary     string    `json:"summary"`
	Blockers    []string  `json:"blockers,omitempty"`
	Clean       bool      `json:"clean"`
	DurationMs  int64     `json:"duration_ms,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

type InboxCard struct {
	Summary       string          `json:"summary"`
	Body          string          `json:"body,omitempty"`
	FilesCreated  []string        `json:"files_created,omitempty"`
	RunID         string          `json:"run_id,omitempty"`
	ArtifactID    string          `json:"artifact_id,omitempty"`
	Artifacts     []Artifact      `json:"artifacts,omitempty"`
	DiffSummary   string          `json:"diff_summary,omitempty"`
	Role          string          `json:"role,omitempty"`
	Model         string          `json:"model,omitempty"`
	RouteReason   string          `json:"route_reason,omitempty"`
	Audit         *AuditReport    `json:"audit,omitempty"`
	PRURL         string          `json:"pr_url,omitempty"`
	PRNumber      int             `json:"pr_number,omitempty"`
	ShipBranch    string          `json:"ship_branch,omitempty"`
	CommitSHA     string          `json:"commit_sha,omitempty"`
	Sensors       []SensorVerdict `json:"sensors,omitempty"`
	Options       []CardOption    `json:"options,omitempty"`
	ChosenOption  string          `json:"chosen_option,omitempty"`
	DecisionNotes string          `json:"decision_notes,omitempty"`
}

type Task struct {
	ID             string     `json:"id"`
	ProjectID      string     `json:"project_id"`
	Title          string     `json:"title"`
	Brief          string     `json:"brief"`
	Kind           TaskKind   `json:"kind"`
	Status         TaskStatus `json:"status"`
	Priority       int        `json:"priority"`
	ClaimedByRunID string     `json:"claimed_by_run_id,omitempty"`
	Card           *InboxCard `json:"card,omitempty"`
	DependsOn      []string   `json:"depends_on,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

type EventKind string

const (
	EventUserMsg      EventKind = "user_msg"
	EventAssistantMsg EventKind = "assistant_msg"
	EventTurnError    EventKind = "turn_error"
	EventLocalCmd     EventKind = "local_cmd"
	EventCodeExec     EventKind = "code_exec"
	EventWorkerEvent  EventKind = "worker_event"
	EventCardDecision EventKind = "card_decision"
	EventClaimMut     EventKind = "claim_mut"
	EventForkMerge    EventKind = "fork_merge"
)

type Event struct {
	ID            string          `json:"id"`
	SessionID     string          `json:"session_id"`
	ParentEventID string          `json:"parent_event_id,omitempty"`
	ProjectID     string          `json:"project_id,omitempty"`
	RunID         string          `json:"run_id,omitempty"`
	Kind          EventKind       `json:"kind"`
	Payload       json.RawMessage `json:"payload"`
	Compiled      bool            `json:"compiled"`
	CreatedAt     time.Time       `json:"created_at"`
}

type ClaimLayer string

const (
	LayerWorldFact   ClaimLayer = "world_fact"
	LayerExperience  ClaimLayer = "experience"
	LayerPreference  ClaimLayer = "preference"
	LayerDecision    ClaimLayer = "decision"
	LayerConstraint  ClaimLayer = "constraint"
	LayerProcedure   ClaimLayer = "procedure"
	LayerMentalModel ClaimLayer = "mental_model"
)

type ClaimStatus string

const (
	ClaimActive       ClaimStatus = "active"
	ClaimSuperseded   ClaimStatus = "superseded"
	ClaimExpired      ClaimStatus = "expired"
	ClaimContradicted ClaimStatus = "contradicted"
)

type ClaimProvenance struct {
	EventID   string `json:"event_id,omitempty"`
	CommitSHA string `json:"commit_sha,omitempty"`
	PRNum     int    `json:"pr_num,omitempty"`
	Command   string `json:"command,omitempty"`
	SourceURL string `json:"source_url,omitempty"`
}

type Claim struct {
	ID           string          `json:"id"`
	Scope        string          `json:"scope"`
	Layer        ClaimLayer      `json:"layer"`
	Statement    string          `json:"statement"`
	Provenance   ClaimProvenance `json:"provenance"`
	Status       ClaimStatus     `json:"status"`
	SupersededBy string          `json:"superseded_by,omitempty"`
	Confidence   float64         `json:"confidence"`
	VerifyCmd    string          `json:"verify_cmd,omitempty"`
	ExpiresAt    *time.Time      `json:"expires_at,omitempty"`
	// Author says who left the note: "chat" or an agent name. About lists other Spaces the
	// note is addressed to, so their next run reads it. Nothing is delivered, nothing wakes.
	Author string `json:"author,omitempty"`
	// Model is the exact model that wrote the note, kept so later audits can judge whether
	// notes help and which models write good ones.
	Model     string    `json:"model,omitempty"`
	About     []string  `json:"about,omitempty"`
	Embedding []float32 `json:"-"`
	Score     float64   `json:"score,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type CompiledContext struct {
	Scope          string    `json:"scope"`
	Version        int       `json:"version"`
	PacketMarkdown string    `json:"packet_markdown"`
	TokenCount     int       `json:"token_count"`
	LastEventID    string    `json:"last_event_id,omitempty"`
	CompiledAt     time.Time `json:"compiled_at"`
}

type RunBudget struct {
	MaxSteps       int     `json:"max_steps"`
	MaxWallSec     int     `json:"max_wall_sec"`
	MaxTokens      int     `json:"max_tokens"`
	MaxInputTokens int     `json:"max_input_tokens,omitempty"`
	MaxCostUSD     float64 `json:"max_cost_usd"`
	MaxStrikes     int     `json:"max_strikes"`
}

func DefaultRunBudget() RunBudget {
	return RunBudget{MaxSteps: 12, MaxWallSec: 600, MaxTokens: 120000, MaxCostUSD: 2.00, MaxStrikes: 3}
}

type RunVerdict struct {
	Success         bool            `json:"success"`
	Summary         string          `json:"summary"`
	ArtifactID      string          `json:"artifact_id,omitempty"`
	OutputArtifacts []Artifact      `json:"output_artifacts,omitempty"`
	FilesCreated    []string        `json:"files_created,omitempty"`
	Sensors         []SensorVerdict `json:"sensors,omitempty"`
	LoopBroken      bool            `json:"loop_broken,omitempty"`
	BudgetHit       string          `json:"budget_hit,omitempty"`
	Error           string          `json:"error,omitempty"`
	Detail          string          `json:"detail,omitempty"`
	// PublishRejection lists the Forge publish checks a kept agent change failed.
	PublishRejection string `json:"publish_rejection,omitempty"`
}

type RunOrigin struct {
	SessionID string `json:"session_id"`
	ProjectID string `json:"project_id,omitempty"`
	TurnID    string `json:"turn_id,omitempty"`
	// Model is the exact model that answered the turn, kept on the notes it leaves.
	Model string `json:"model,omitempty"`
}

type Run struct {
	Origin          *RunOrigin  `json:"origin,omitempty"`
	ID              string      `json:"id"`
	TaskID          string      `json:"task_id,omitempty"`
	ProjectID       string      `json:"project_id"`
	Engine          string      `json:"engine"`
	TankID          string      `json:"tank_id,omitempty"`
	Role            string      `json:"role,omitempty"`
	Model           string      `json:"model"`
	RouteReason     string      `json:"route_reason,omitempty"`
	WorkerDriver    string      `json:"worker_driver"`
	Mode            string      `json:"mode"`
	TraceID         string      `json:"trace_id,omitempty"`
	Status          string      `json:"status"`
	Brief           string      `json:"brief,omitempty"`
	StatusReason    string      `json:"status_reason,omitempty"`
	StatusActor     string      `json:"status_actor,omitempty"`
	StatusChangedAt *time.Time  `json:"status_changed_at,omitempty"`
	Steps           int         `json:"steps"`
	InputTokens     int         `json:"input_tokens"`
	CachedTokens    int         `json:"cached_tokens"`
	OutputTokens    int         `json:"output_tokens"`
	CostUSD         float64     `json:"cost_usd"`
	Budget          RunBudget   `json:"budget"`
	Verdict         *RunVerdict `json:"verdict,omitempty"`
	Error           string      `json:"error,omitempty"`
	StartedAt       time.Time   `json:"started_at"`
	FinishedAt      *time.Time  `json:"finished_at,omitempty"`
}

type ModelPolicy struct {
	Scope        string    `json:"scope"`
	Role         string    `json:"role"`
	PrimaryModel string    `json:"primary_model"`
	Fallbacks    []string  `json:"fallbacks,omitempty"`
	Enabled      bool      `json:"enabled"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type ScoreboardRow struct {
	Role           string    `json:"role"`
	Model          string    `json:"model"`
	Runs           int64     `json:"runs"`
	Passes         int64     `json:"passes"`
	PassRate       float64   `json:"pass_rate"`
	TotalSteps     int64     `json:"total_steps"`
	AvgSteps       float64   `json:"avg_steps"`
	SpeedSamples   int64     `json:"speed_samples"`
	AvgTokPerSec   float64   `json:"avg_tok_per_sec"`
	AvgTTFTMs      float64   `json:"avg_ttft_ms"`
	CompareWins    int64     `json:"compare_wins"`
	ActualSpendUSD float64   `json:"actual_spend_usd"`
	ListValueUSD   float64   `json:"list_value_usd"`
	SavingsUSD     float64   `json:"savings_usd"`
	UpdatedAt      time.Time `json:"updated_at"`
}

type ScoreboardSample struct {
	Role           string
	Model          string
	Passed         bool
	Steps          int
	TokPerSec      float64
	TTFTMs         int64
	ActualSpendUSD float64
	ListValueUSD   float64
}

type RunStep struct {
	ID           string     `json:"id"`
	RunID        string     `json:"run_id"`
	ProjectID    string     `json:"project_id"`
	Seq          int        `json:"seq"`
	StepName     string     `json:"step_name"`
	Phase        string     `json:"phase"`
	Status       string     `json:"status"`
	Role         string     `json:"role,omitempty"`
	Model        string     `json:"model,omitempty"`
	RouteReason  string     `json:"route_reason,omitempty"`
	Summary      string     `json:"summary,omitempty"`
	FilesTouched []string   `json:"files_touched,omitempty"`
	StdoutTail   string     `json:"stdout_tail,omitempty"`
	StderrTail   string     `json:"stderr_tail,omitempty"`
	Thinking     string     `json:"thinking,omitempty"`
	Attempt      int        `json:"attempt,omitempty"`
	Detail       string     `json:"detail,omitempty"`
	WaitReason   string     `json:"wait_reason,omitempty"`
	WaitMs       int64      `json:"wait_ms,omitempty"`
	OutputTokens int        `json:"output_tokens,omitempty"`
	TokensPerSec float64    `json:"tokens_per_sec,omitempty"`
	ElapsedMs    int64      `json:"elapsed_ms,omitempty"`
	StartedAt    time.Time  `json:"started_at"`
	FinishedAt   *time.Time `json:"finished_at,omitempty"`
}

type RunSteer struct {
	ID          string     `json:"id"`
	RunID       string     `json:"run_id"`
	Message     string     `json:"message"`
	CreatedAt   time.Time  `json:"created_at"`
	AppliedAt   *time.Time `json:"applied_at,omitempty"`
	AppliedStep string     `json:"applied_step,omitempty"`
}

type Artifact struct {
	ID          string    `json:"id"`
	ProjectID   string    `json:"project_id,omitempty"`
	RunID       string    `json:"run_id,omitempty"`
	Filename    string    `json:"filename,omitempty"`
	MimeType    string    `json:"mime_type"`
	ContentType string    `json:"content_type,omitempty"`
	SizeBytes   int64     `json:"size_bytes"`
	SHA256      string    `json:"sha256"`
	DownloadURL string    `json:"download_url,omitempty"`
	StoragePath string    `json:"-"`
	CreatedAt   time.Time `json:"created_at"`
}

type Recipe struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	Scope         string    `json:"scope"`
	Description   string    `json:"description"`
	TypeScriptSig string    `json:"typescript_sig"`
	CodeJS        string    `json:"code_js"`
	SuccessCount  int       `json:"success_count"`
	Approved      bool      `json:"approved"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type Tank struct {
	ID                string     `json:"id"`
	LogicalModel      string     `json:"logical_model"`
	EngineAdapter     string     `json:"engine_adapter"`
	Endpoint          string     `json:"endpoint"`
	ProviderSecretRef string     `json:"provider_secret_ref,omitempty"`
	CostTier          string     `json:"cost_tier"`
	WindowType        string     `json:"window_type"`
	RemainingPct      float64    `json:"remaining_pct"`
	ResetAt           *time.Time `json:"reset_at,omitempty"`
	Priority          int        `json:"priority"`
	Enabled           bool       `json:"enabled"`
}

type TankUsage struct {
	LogicalModel string    `json:"logical_model"`
	Requests     int64     `json:"requests"`
	InputTokens  int64     `json:"input_tokens"`
	CachedTokens int64     `json:"cached_tokens"`
	OutputTokens int64     `json:"output_tokens"`
	CostUSD      float64   `json:"cost_usd"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type Evaluation struct {
	ID                  string    `json:"id"`
	TaskID              string    `json:"task_id,omitempty"`
	ProjectID           string    `json:"project_id"`
	Category            string    `json:"category"`
	ChampionRunID       string    `json:"champion_run_id"`
	ChallengerRunID     string    `json:"challenger_run_id"`
	ChampionSensorsOK   bool      `json:"champion_sensors_ok"`
	ChallengerSensorsOK bool      `json:"challenger_sensors_ok"`
	HumanWinner         string    `json:"human_winner,omitempty"`
	Notes               string    `json:"notes,omitempty"`
	CreatedAt           time.Time `json:"created_at"`
}

type PushSubscriptionRecord struct {
	ID        string    `json:"id"`
	Endpoint  string    `json:"endpoint"`
	P256DH    string    `json:"p256dh"`
	Auth      string    `json:"auth"`
	UserAgent string    `json:"user_agent,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

type SplitProjectRequest struct {
	NewProjectID string   `json:"new_project_id"`
	NewName      string   `json:"new_name"`
	RepoURLs     []string `json:"repo_urls,omitempty"`
	TaskIDs      []string `json:"task_ids,omitempty"`
	ClaimIDs     []string `json:"claim_ids,omitempty"`
}

// ForgeChangeStatus tracks the lifecycle state of a living Git change in The Forge.
type ForgeChangeStatus string

const (
	ForgeStatusForging   ForgeChangeStatus = "forging"
	ForgeStatusFrozen    ForgeChangeStatus = "frozen"
	ForgeStatusGate      ForgeChangeStatus = "gate"
	ForgeStatusReady     ForgeChangeStatus = "ready"
	ForgeStatusLanded    ForgeChangeStatus = "landed"
	ForgeStatusAbandoned ForgeChangeStatus = "abandoned"
	ForgeStatusConflict  ForgeChangeStatus = "conflict"
	ForgeStatusFailed    ForgeChangeStatus = "failed"
	ForgeStatusDeclined  ForgeChangeStatus = "declined"
)

// ForgeRepoOp records the pre-land and post-land commits for one attached repo in a multi-repo Space.
type ForgeRepoOp struct {
	PreOpID  string `json:"pre_op_id,omitempty"`
	PostOpID string `json:"post_op_id,omitempty"`
	CommitID string `json:"commit_id,omitempty"`
}

// ForgeChange represents one node in a Space's living change graph.
type ForgeChange struct {
	ID                   string                 `json:"id"`
	SpaceID              string                 `json:"space_id"`
	ChangeID             string                 `json:"change_id"`
	ShortID              string                 `json:"short_id"`
	Number               int64                  `json:"number"`
	DisplayID            string                 `json:"display_id"`
	Brief                string                 `json:"brief,omitempty"`
	RetryOf              string                 `json:"retry_of,omitempty"`
	PrevStatus           ForgeChangeStatus      `json:"prev_status,omitempty"`
	StatusReason         string                 `json:"status_reason,omitempty"`
	StatusActor          string                 `json:"status_actor,omitempty"`
	StatusChangedAt      *time.Time             `json:"status_changed_at,omitempty"`
	Gate                 *ForgeGate             `json:"gate,omitempty"`
	CommitID             string                 `json:"commit_id,omitempty"`
	ParentIDs            []string               `json:"parent_ids,omitempty"`
	RunID                string                 `json:"run_id,omitempty"`
	Title                string                 `json:"title"`
	Summary              string                 `json:"summary,omitempty"`
	Status               ForgeChangeStatus      `json:"status"`
	HasConflict          bool                   `json:"has_conflict"`
	BehaviorChanged      bool                   `json:"behavior_changed"`
	DiffAST              string                 `json:"diff_ast,omitempty"`
	DiffText             string                 `json:"diff_text,omitempty"`
	Additions            int                    `json:"additions"`
	Deletions            int                    `json:"deletions"`
	PreviewURL           string                 `json:"preview_url,omitempty"`
	ScreenshotArtifactID string                 `json:"screenshot_artifact_id,omitempty"`
	PreLandOpID          string                 `json:"pre_land_op_id,omitempty"`
	PostLandOpID         string                 `json:"post_land_op_id,omitempty"`
	RepoOps              map[string]ForgeRepoOp `json:"repo_ops,omitempty"`
	Files                map[string]string      `json:"files,omitempty"`
	DeletedFiles         []string               `json:"deleted_files,omitempty"`
	CreatedAt            time.Time              `json:"created_at"`
	UpdatedAt            time.Time              `json:"updated_at"`
}

type ForgeGate struct {
	Question string            `json:"question"`
	Causes   []ForgeGateCause  `json:"causes"`
	Options  []ForgeGateOption `json:"options"`
	AtStake  string            `json:"at_stake"`
	TaskID   string            `json:"task_id"`
}

type ForgeGateCause struct {
	Model    string `json:"model"`
	Attempts int    `json:"attempts"`
	Reason   string `json:"reason"`
}

type ForgeGateOption struct {
	Key         string   `json:"key"`
	Label       string   `json:"label"`
	Model       string   `json:"model,omitempty"`
	Tier        string   `json:"tier,omitempty"`
	Pool        string   `json:"pool,omitempty"`
	PoolLeftPct *float64 `json:"pool_left_pct,omitempty"`
	PoolWindow  string   `json:"pool_window,omitempty"`
}

// SpaceSymbol stores a SCIP or structural AST symbol definition and caller summary for zero-grep context.
type SpaceSymbol struct {
	ID         string    `json:"id"`
	SpaceID    string    `json:"space_id"`
	FilePath   string    `json:"file_path"`
	SymbolName string    `json:"symbol_name"`
	Kind       string    `json:"kind"`
	Signature  string    `json:"signature,omitempty"`
	Line       int       `json:"line"`
	Callers    []string  `json:"callers,omitempty"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// ForgeXRayEvent records a process, file, network, or kernel-blocked security event for a Forge Change.
type ForgeXRayEvent struct {
	ID        string    `json:"id"`
	ChangeID  string    `json:"change_id"`
	RunID     string    `json:"run_id,omitempty"`
	Source    string    `json:"source"` // tetragon | kernel | worker
	Kind      string    `json:"kind"`   // exec | file | net | blocked
	Binary    string    `json:"binary,omitempty"`
	Target    string    `json:"target,omitempty"`
	Detail    string    `json:"detail,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// ForgeCheckpoint captures a durable freeze-time snapshot (CRIU archive or workspace state) for a Forge Change.
type ForgeCheckpoint struct {
	ID         string    `json:"id"`
	ChangeID   string    `json:"change_id"`
	RunID      string    `json:"run_id,omitempty"`
	StepNum    int       `json:"step_num"`
	Kind       string    `json:"kind"` // criu | workspace
	Blake3Hash string    `json:"blake3_hash,omitempty"`
	CommitID   string    `json:"commit_id,omitempty"`
	StateJSON  string    `json:"state_json,omitempty"`
	SizeBytes  int64     `json:"size_bytes"`
	CreatedAt  time.Time `json:"created_at"`
}

// PasskeyCredential stores a registered WebAuthn passkey (ES256/RS256) with optional PRF E2EE capability.
type PasskeyCredential struct {
	ID            string     `json:"id"`
	UserID        string     `json:"user_id"`
	CredentialID  string     `json:"credential_id"`
	PublicKeyCOSE []byte     `json:"-"`
	SignCount     uint32     `json:"sign_count"`
	Name          string     `json:"name"`
	PRFSupported  bool       `json:"prf_supported"`
	CreatedAt     time.Time  `json:"created_at"`
	LastUsedAt    *time.Time `json:"last_used_at,omitempty"`
}

// SearchCapabilities reports active database search extensions and indexes detected at startup.
type SearchCapabilities struct {
	Driver      Driver   `json:"driver"`
	PgVector    bool     `json:"pgvector"`
	VectorScale bool     `json:"vectorscale"`
	PgTrgm      bool     `json:"pg_trgm"`
	PgSearch    bool     `json:"pg_search"`
	Engines     []string `json:"engines"`
}

// TraceSpan persists one distributed trace span for inspection via /api/v1/traces/{trace_id} and /api/v1/runs/{id}/trace.
type TraceSpan struct {
	ID           string         `json:"id"`
	TraceID      string         `json:"trace_id"`
	SpanID       string         `json:"span_id"`
	ParentSpanID string         `json:"parent_span_id,omitempty"`
	RunID        string         `json:"run_id,omitempty"`
	SpaceID      string         `json:"space_id,omitempty"`
	Op           string         `json:"op"`
	Service      string         `json:"service"`
	Status       string         `json:"status"`
	StartedAt    time.Time      `json:"started_at"`
	DurationMs   int64          `json:"duration_ms"`
	Attrs        map[string]any `json:"attrs,omitempty"`
}

type SplitProjectResult struct {
	SourceProject *Project `json:"source_project"`
	NewProject    *Project `json:"new_project"`
	MovedRepos    int      `json:"moved_repos"`
	MovedTasks    int      `json:"moved_tasks"`
	MovedClaims   int      `json:"moved_claims"`
}

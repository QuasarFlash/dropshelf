package api

import (
	"net/http"
	"slices"
	"strings"

	"github.com/dropshelf/dropshelf/internal/config"
	"github.com/dropshelf/dropshelf/internal/store"
)

// InstanceRepr is what the dashboard needs to know about this instance before it renders a form.
// Nothing here is secret; the values are the public consequences of the configuration.
type InstanceRepr struct {
	Version string `json:"version"`
	// BaseURL is the instance's public address, without a trailing slash: where its dashboard, API
	// and start.md are. A client builds links from it rather than from where it was loaded.
	BaseURL      string              `json:"baseURL"`
	Types        []string            `json:"types"`        // the drop types this instance accepts on create
	AuthProvider string              `json:"authProvider"` // none or oidc
	BaseDomain   string              `json:"baseDomain"`
	Retention    RetentionRulesRepr  `json:"retention"`
	Limits       LimitsRepr          `json:"limits"`
	Tokens       TokenRulesRepr      `json:"tokens"`
	Deploy       DeployRulesRepr     `json:"deploy"`
	Social       SocialRulesRepr     `json:"social"`
	Visibility   VisibilityRulesRepr `json:"visibility"`
	Profiles     ProfileRulesRepr    `json:"profiles"`
	Platform     PlatformRepr        `json:"platform"`
	MCP          MCPRepr             `json:"mcp"`
	// Features are the capabilities registered in this build (RegisterFeature), sorted, so a client
	// shows what the server serves.
	Features []string `json:"features"`
}

// MCPRepr is how an MCP client connects to this instance: the endpoint, and whether it signs in
// through the OAuth server (design 2026-10-03 section 5.13) or needs a personal access token. The
// dashboard's Connect page renders its commands from it.
type MCPRepr struct {
	URL   string `json:"url"`
	OAuth bool   `json:"oauth"`
}

// PlatformRepr says which platform APIs this instance serves. A capability that is off is reported
// as off rather than omitted, because an agent that finds no field cannot tell "off" from "an older
// instance" (design section 11).
type PlatformRepr struct {
	DB         PlatformDBRepr         `json:"db"`
	Assets     PlatformAssetsRepr     `json:"assets"`
	Connectors PlatformConnectorsRepr `json:"connectors"`
}

// PlatformConnectorsRepr is connectors (design 2026-10-26 section 5): whether a drop may declare
// queries and the dashboard shows the Connectors page.
type PlatformConnectorsRepr struct {
	Enabled bool `json:"enabled"`
	// ListedQueries is whether a query a drop lists can be found and asked by members' agents. It is
	// left out when they cannot, as an instance built before it leaves it out.
	ListedQueries bool `json:"listedQueries,omitempty"`
}

// PlatformAssetsRepr is uploaded assets (design 2026-10-04 section 14): whether they are on, and the
// instance's limits. /_dropshelf/limits answers a drop's limits.
type PlatformAssetsRepr struct {
	Enabled bool                      `json:"enabled"`
	Limits  *PlatformAssetsLimitsRepr `json:"limits,omitempty"`
}

type PlatformAssetsLimitsRepr struct {
	MaxFileBytes             int64 `json:"maxFileBytes"`
	MaxBytesPerDrop          int64 `json:"maxBytesPerDrop"`
	WritesPerMinutePerMember int   `json:"writesPerMinutePerMember"`
}

type PlatformDBRepr struct {
	Enabled bool                  `json:"enabled"`
	Limits  *PlatformDBLimitsRepr `json:"limits,omitempty"`
}

// PlatformDBLimitsRepr is the caps the drop host enforces, for the skill file's rules and the
// dashboard's Data card. The subscriber caps are per replica.
type PlatformDBLimitsRepr struct {
	MaxCollectionsPerDrop    int   `json:"maxCollectionsPerDrop"`
	MaxDocsPerDrop           int   `json:"maxDocsPerDrop"`
	MaxDocsPerMemberPerDrop  int   `json:"maxDocsPerMemberPerDrop"`
	MaxDocBytes              int64 `json:"maxDocBytes"`
	MaxBytesPerDrop          int64 `json:"maxBytesPerDrop"`
	MaxImportBytes           int64 `json:"maxImportBytes"`
	WritesPerMinutePerMember int   `json:"writesPerMinutePerMember"`
	MaxSubscribersPerDrop    int   `json:"maxSubscribersPerDrop"`
	MaxSubscribersPerMember  int   `json:"maxSubscribersPerMember"`
}

// ProfileRulesRepr is what the dashboard needs before it renders a profile editor: the same two caps
// the routes enforce, read from the same configuration.
type ProfileRulesRepr struct {
	MaxAvatarBytes int64 `json:"maxAvatarBytes"`
	MaxBioBytes    int   `json:"maxBioBytes"`
}

// SocialRulesRepr is what the dashboard needs before it renders a comment box: the same byte cap
// addComment enforces, read from the same configuration.
type SocialRulesRepr struct {
	MaxCommentBytes int `json:"maxCommentBytes"`
}

type DeployRulesRepr struct {
	KeepHistory int `json:"keepHistory"` // versions that were live kept per drop besides the live one
	KeepDrafts  int `json:"keepDrafts"`  // drafts kept per drop
}

type RetentionRulesRepr struct {
	ArchiveMaxAgeDays int      `json:"archiveMaxAgeDays,omitempty"`
	Default           string   `json:"default"`   // e.g. 7d
	Presets           []string `json:"presets"`   // e.g. [1d 7d 30d]
	MaxCustom         string   `json:"maxCustom"` // e.g. 365d
	AllowForever      bool     `json:"allowForever"`
}

type LimitsRepr struct {
	MaxArchivedBytesPerUser int64 `json:"maxArchivedBytesPerUser,omitempty"`
	MaxZipBytes             int64 `json:"maxZipBytes"`
	MaxFiles                int   `json:"maxFiles"`
	MaxFileBytes            int64 `json:"maxFileBytes"`
	MaxTotalBytes           int64 `json:"maxTotalBytes"`
	MaxDropsPerUser         int   `json:"maxDropsPerUser"` // 0 means unlimited
	// MaxLiveBytesPerUser is the bytes of a member's live deploys, summed over their drops. 0 means
	// unlimited. What applies to one member is on their own /me.
	MaxLiveBytesPerUser int64 `json:"maxLiveBytesPerUser"`
}

type TokenRulesRepr struct {
	DefaultTTL string `json:"defaultTTL"` // e.g. 90d
	MaxTTL     string `json:"maxTTL"`     // e.g. 365d
}

// InstanceFromConfig builds the representation once at wiring time. Durations render in the
// configuration's own vocabulary, whole days as Nd and anything finer in Go's format (12h0m0s),
// which is what config.Duration reads back and so what the API accepts on a retention change or a
// token creation. One vocabulary, both directions.
func InstanceFromConfig(cfg *config.Config, version string) InstanceRepr {
	presets := make([]string, 0, len(cfg.Retention.Presets))
	for _, p := range cfg.Retention.Presets {
		presets = append(presets, p.String())
	}
	platform := PlatformRepr{DB: PlatformDBRepr{Enabled: cfg.Platform.DB.Enabled}, Assets: PlatformAssetsRepr{Enabled: cfg.Platform.Assets.Enabled},
		Connectors: PlatformConnectorsRepr{Enabled: cfg.Connectors.Enabled, ListedQueries: cfg.Connectors.Enabled && cfg.Connectors.ListedQueries}}
	if fl := cfg.Platform.Assets; fl.Enabled {
		platform.Assets.Limits = &PlatformAssetsLimitsRepr{MaxFileBytes: int64(fl.MaxFileBytes), MaxBytesPerDrop: int64(fl.MaxBytesPerDrop),
			WritesPerMinutePerMember: fl.WritesPerMinutePerMember}
	}
	if d := cfg.Platform.DB; d.Enabled {
		platform.DB.Limits = &PlatformDBLimitsRepr{MaxCollectionsPerDrop: d.MaxCollectionsPerDrop, MaxDocsPerDrop: d.MaxDocsPerDrop,
			MaxDocsPerMemberPerDrop: d.MaxDocsPerMemberPerDrop, MaxDocBytes: int64(d.MaxDocBytes), MaxBytesPerDrop: int64(d.MaxBytesPerDrop), MaxImportBytes: int64(d.MaxImportBytes),
			WritesPerMinutePerMember: d.WritesPerMinutePerMember, MaxSubscribersPerDrop: d.MaxSubscribersPerDrop, MaxSubscribersPerMember: d.MaxSubscribersPerMember}
	}
	return InstanceRepr{
		Version:      version,
		Types:        slices.Clone(store.Types),
		AuthProvider: cfg.Auth.Provider,
		BaseDomain:   cfg.Server.BaseDomain,
		BaseURL:      strings.TrimSuffix(cfg.Server.PublicBaseURL, "/"),
		Retention: RetentionRulesRepr{ArchiveMaxAgeDays: int(cfg.Retention.ArchiveMaxAge.D().Hours() / 24), Default: cfg.Retention.Default.String(), Presets: presets,
			MaxCustom: cfg.Retention.MaxCustom.String(), AllowForever: cfg.Retention.AllowForever},
		Limits: LimitsRepr{MaxZipBytes: int64(cfg.Deploy.MaxZipBytes), MaxFiles: cfg.Deploy.MaxFiles,
			MaxFileBytes: int64(cfg.Deploy.MaxFileBytes), MaxTotalBytes: int64(cfg.Deploy.MaxTotalBytes),
			MaxArchivedBytesPerUser: int64(cfg.Limits.MaxArchivedBytesPerUser), MaxDropsPerUser: cfg.Limits.MaxDropsPerUser, MaxLiveBytesPerUser: int64(cfg.Limits.MaxLiveBytesPerUser)},
		Tokens:     TokenRulesRepr{DefaultTTL: cfg.Tokens.DefaultTTL.String(), MaxTTL: cfg.Tokens.MaxTTL.String()},
		Deploy:     DeployRulesRepr{KeepHistory: cfg.Deploy.KeepHistory, KeepDrafts: cfg.Deploy.KeepDrafts},
		Social:     SocialRulesRepr{MaxCommentBytes: cfg.Social.MaxCommentBytes},
		Visibility: VisibilityRulesRepr{AllowPrivate: cfg.Visibility.AllowPrivate},
		Profiles:   ProfileRulesRepr{MaxAvatarBytes: int64(cfg.Profiles.MaxAvatarBytes), MaxBioBytes: cfg.Profiles.MaxBioBytes},
		Platform:   platform,
		MCP: MCPRepr{URL: strings.TrimSuffix(cfg.Server.PublicBaseURL, "/") + "/mcp",
			OAuth: cfg.Auth.Provider == "oidc" && cfg.Auth.OAuth.Enabled},
		Features: Features(),
	}
}

func (h *handlers) instance(w http.ResponseWriter, r *http.Request) {
	in := h.Instance
	in.Features = Features() // a feature can turn off while the server runs
	writeJSON(w, http.StatusOK, in)
}

// VisibilityRulesRepr says which visibilities a drop may be given here: private only once the
// operator has turned it on (visibility.allowPrivate).
type VisibilityRulesRepr struct {
	AllowPrivate bool `json:"allowPrivate"`
}

package api

import (
	"encoding/json"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/config"
	"github.com/dropshelf/dropshelf/internal/retention"
)

func TestInstanceFromConfig(t *testing.T) {
	c := config.Default()
	c.Server.BaseDomain = "drop.example.com"
	c.Auth.Provider = "none"
	c.Retention.Presets = []config.Duration{config.Duration(24 * time.Hour), config.Duration(30 * 24 * time.Hour)}
	got := InstanceFromConfig(c, "1.2.3")
	require.Equal(t, "1.2.3", got.Version)
	require.Equal(t, "none", got.AuthProvider)
	require.Equal(t, "drop.example.com", got.BaseDomain)
	require.Equal(t, RetentionRulesRepr{Default: "30d", Presets: []string{"1d", "30d"}, MaxCustom: "365d", AllowForever: true}, got.Retention)
	require.Equal(t, LimitsRepr{MaxZipBytes: 100 << 20, MaxFiles: 5000, MaxFileBytes: 25 << 20, MaxTotalBytes: 500 << 20, MaxDropsPerUser: 100}, got.Limits)
	c.Limits.MaxLiveBytesPerUser = config.Bytes(5 << 30)
	require.Equal(t, int64(5<<30), InstanceFromConfig(c, "1.2.3").Limits.MaxLiveBytesPerUser, "the storage quota the deploy service enforces")
	require.Equal(t, TokenRulesRepr{DefaultTTL: "90d", MaxTTL: "365d"}, got.Tokens)
	require.Equal(t, DeployRulesRepr{KeepHistory: 5, KeepDrafts: 5}, got.Deploy)
	require.Equal(t, SocialRulesRepr{MaxCommentBytes: 4096}, got.Social)
	// Private waits for the operator by default (the N-1 rule): the dashboard offers it only once on.
	require.False(t, got.Visibility.AllowPrivate)
	c.Visibility.AllowPrivate = true
	require.True(t, InstanceFromConfig(c, "1.2.3").Visibility.AllowPrivate)
}

// The dashboard says how many versions a drop keeps, and the reaper reads the same field off the
// same Config. So the answer has to be this instance's configured count rather than the default,
// including the 0 that means no history at all.
func TestInstanceReportsTheConfiguredKeepHistory(t *testing.T) {
	c := config.Default()
	c.Deploy.KeepHistory = 3
	require.Equal(t, 3, InstanceFromConfig(c, "1.2.3").Deploy.KeepHistory)
	c.Deploy.KeepHistory = 0
	require.Equal(t, 0, InstanceFromConfig(c, "1.2.3").Deploy.KeepHistory,
		"an instance that keeps nothing says so rather than falling back to the default")
}

// The endpoint is worth having only if what it reports is what the server enforces, rather than a
// second copy of the rules that can drift from them. Both are read from one Config, and this pins
// the consequence: every retention the dashboard offers is one retention.Rules accepts, the maximum
// it bounds a custom field with is really the maximum, the default it preselects is what an omitted
// retention resolves to, and the token lifetimes it renders parse back through the same type
// createToken reads expiresIn with.
func TestInstanceReportsWhatTheServerEnforces(t *testing.T) {
	c := config.Default()
	c.Retention.Default = config.Duration(2 * 24 * time.Hour)
	c.Retention.MaxCustom = config.Duration(30 * 24 * time.Hour)
	c.Retention.Presets = []config.Duration{config.Duration(24 * time.Hour), config.Duration(30 * 24 * time.Hour)}
	c.Tokens.DefaultTTL = config.Duration(12 * time.Hour)
	got := InstanceFromConfig(c, "1.2.3")
	rules := retention.RulesFrom(c.Retention)

	offers := append([]string{}, got.Retention.Presets...)
	for _, offered := range append(offers, got.Retention.MaxCustom) {
		policy, err := rules.Parse(offered)
		require.NoError(t, err, "the endpoint offers %s but the rules refuse it", offered)
		require.Equal(t, offered, policy.String())
	}
	_, err := rules.Parse("31d")
	require.ErrorIs(t, err, retention.ErrInvalid, "maxCustom is the largest the rules take, not a suggestion")
	def, err := rules.Parse("")
	require.NoError(t, err)
	require.Equal(t, got.Retention.Default, def.String())
	forever, err := rules.Parse("forever")
	require.NoError(t, err)
	require.Nil(t, forever.Days)
	require.True(t, got.Retention.AllowForever, "the option is offered exactly when the rules allow it")

	// The other half of "exactly when": on an instance that forbids forever retention the endpoint must
	// not offer it, and the rules must refuse it if something asks anyway. One test for both, because
	// the point of the endpoint is that the two cannot disagree.
	noForever := *c
	noForever.Retention.AllowForever = false
	require.False(t, InstanceFromConfig(&noForever, "1.2.3").Retention.AllowForever,
		"the option is not offered when the rules refuse it")
	_, err = retention.RulesFrom(noForever.Retention).Parse("forever")
	require.ErrorIs(t, err, retention.ErrInvalid, "and the rules refuse it when it is not offered")

	// A lifetime renders in the configuration's own vocabulary, whole days as Nd and anything finer in
	// Go's format, and both are read back by the type createToken parses expiresIn with.
	require.Equal(t, "365d", got.Tokens.MaxTTL)
	require.Equal(t, "12h0m0s", got.Tokens.DefaultTTL)
	for rendered, want := range map[string]config.Duration{
		got.Tokens.DefaultTTL: c.Tokens.DefaultTTL,
		got.Tokens.MaxTTL:     c.Tokens.MaxTTL,
	} {
		var back config.Duration
		require.NoError(t, back.UnmarshalText([]byte(rendered)), "createToken would refuse the lifetime the form shows")
		require.Equal(t, want, back, "and it reads back as the lifetime configured")
	}
}

func TestInstanceRoute(t *testing.T) {
	f := newFixture(t)
	rr, out := f.do(t, call{method: "GET", path: "/api/v1/instance", user: "alice"})
	require.Equal(t, 200, rr.Code, rr.Body.String())
	require.Equal(t, "test", out["authProvider"])
	ret := out["retention"].(map[string]any)
	require.Equal(t, "7d", ret["default"])
	require.Equal(t, []any{"1d", "7d"}, ret["presets"])
	rr, _ = f.do(t, call{method: "GET", path: "/api/v1/instance", user: "nobody"})
	require.Equal(t, 401, rr.Code, "authenticated like the rest of the API")
}

// The features list is what this build registered, once each and sorted, so a client can tell what
// the server serves before it calls it.
func TestInstanceReportsTheRegisteredFeatures(t *testing.T) {
	var on atomic.Bool
	on.Store(true)
	RegisterFeature(Feature{Name: "badges", Active: on.Load})
	RegisterFeature(Feature{Name: "badges"})
	got := InstanceFromConfig(config.Default(), "test").Features
	require.Subset(t, got, []string{"assets", "badges", "connectors", "db"})
	require.Equal(t, 1, strings.Count(strings.Join(got, ","), "badges"), "registered twice, listed once")
	require.True(t, slices.IsSorted(got))

	on.Store(false)
	require.NotContains(t, Features(), "badges", "a feature that turned off leaves the answer")
	require.Contains(t, Features(), "connectors")
}

// The comment cap the endpoint reports has to be this instance's, because addComment enforces the
// same field of the same Config: a dashboard told 4096 by an instance that refuses everything over
// 500 would let a person write a comment the server then rejects.
func TestInstanceReportsTheConfiguredCommentCap(t *testing.T) {
	c := config.Default()
	c.Social.MaxCommentBytes = 500
	require.Equal(t, 500, InstanceFromConfig(c, "1.2.3").Social.MaxCommentBytes)
}

func TestInstanceReportsThePlatformSwitch(t *testing.T) {
	c := config.Default()
	off := InstanceFromConfig(c, "1").Platform.DB
	require.False(t, off.Enabled)
	require.Nil(t, off.Limits, "an instance with the feature off reports the switch and nothing else")
	c.Platform.DB.Enabled = true
	on := InstanceFromConfig(c, "1").Platform.DB
	require.True(t, on.Enabled)
	require.NotNil(t, on.Limits)
	require.Equal(t, 20000, on.Limits.MaxDocsPerDrop)
	require.Equal(t, int64(64<<10), on.Limits.MaxDocBytes)
	b, err := json.Marshal(InstanceFromConfig(config.Default(), "1"))
	require.NoError(t, err)
	require.Contains(t, string(b), `"platform":{"db":{"enabled":false},"assets":{"enabled":false},"connectors":{"enabled":false}}`)
}

// TestInstanceReportsAssets: uploaded assets are off unless switched on, said so rather than left out, and
// carry the instance's defaults when on (design 2026-10-04 section 14.1).
func TestInstanceReportsFiles(t *testing.T) {
	c := config.Default()
	require.False(t, InstanceFromConfig(c, "1").Platform.Assets.Enabled)
	require.Nil(t, InstanceFromConfig(c, "1").Platform.Assets.Limits)
	c.Platform.Assets.Enabled = true
	on := InstanceFromConfig(c, "1").Platform.Assets
	require.True(t, on.Enabled)
	require.Equal(t, &PlatformAssetsLimitsRepr{MaxFileBytes: 25 << 20, MaxBytesPerDrop: 500 << 20, WritesPerMinutePerMember: 30}, on.Limits)
}

func TestInstanceSpellsTheForeverSwitch(t *testing.T) {
	b, err := json.Marshal(InstanceFromConfig(config.Default(), "1.2.3"))
	require.NoError(t, err)
	require.Contains(t, string(b), `"allowForever":true`)
	require.NotContains(t, string(b), "allowPinned")
}

func TestInstanceReportsTheImportCap(t *testing.T) {
	cfg := config.Default()
	cfg.Platform.DB.Enabled = true
	inst := InstanceFromConfig(cfg, "t")
	require.Equal(t, int64(16<<20), inst.Platform.DB.Limits.MaxImportBytes)
}

func TestInstanceReportsConnectors(t *testing.T) {
	c := config.Default()
	c.Server.BaseDomain = "drop.example.com"
	c.Auth.Provider = "none"
	require.False(t, InstanceFromConfig(c, "1").Platform.Connectors.Enabled)
	require.False(t, InstanceFromConfig(c, "1").Platform.Connectors.ListedQueries, "nothing is listed with connectors off")
	c.Connectors.Enabled = true
	got := InstanceFromConfig(c, "1")
	require.True(t, got.Platform.Connectors.Enabled)
	b, err := json.Marshal(got.Platform)
	require.NoError(t, err)
	require.Contains(t, string(b), `"connectors":{"enabled":true,"listedQueries":true}`, "listed queries are on unless switched off")
	c.Connectors.ListedQueries = false
	require.False(t, InstanceFromConfig(c, "1").Platform.Connectors.ListedQueries)
}

// The dashboard builds the line a member pastes into their agent from the instance's own address,
// never from the page's location (design 2026-11-12, agent onboarding).
func TestTheInstanceAnswerNamesItsBaseURL(t *testing.T) {
	cfg := config.Default()
	cfg.Server.PublicBaseURL = "https://drop.example.com/"
	got := InstanceFromConfig(cfg, "v1.2.0")
	require.Equal(t, "https://drop.example.com", got.BaseURL, "no trailing slash")
}

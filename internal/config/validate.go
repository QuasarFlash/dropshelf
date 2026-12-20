package config

import (
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"strings"
	"time"
)

// ValidationErrors lists every configuration problem found.
type ValidationErrors struct{ Problems []string }

func (v *ValidationErrors) Error() string {
	return "config: " + strings.Join(v.Problems, "\n        ")
}

func (v *ValidationErrors) add(format string, args ...any) {
	v.Problems = append(v.Problems, fmt.Sprintf(format, args...))
}

const day = 24 * time.Hour

// wholeDays reports whether d is at least one day and an exact multiple of a day.
// Retention is expressed in whole days everywhere below the config: retention.RulesFrom
// divides by 24h, so anything finer silently floors, and 12h would become 0 days.
func wholeDays(d time.Duration) bool { return d >= day && d%day == 0 }

func oneOf(v string, allowed ...string) bool {
	for _, a := range allowed {
		if v == a {
			return true
		}
	}
	return false
}

// absPath cleans a configured path and makes it absolute, so a relative path in one setting and an
// absolute one in another are still compared as the same place. It reports false for an empty path,
// which names nothing to compare: filepath.Abs("") is the working directory, and every relative path
// would then look nested inside it.
func absPath(p string) (string, bool) {
	if p == "" {
		return "", false
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", false
	}
	return abs, true
}

// withinDir reports whether path is dir itself or sits below it. Both arguments are cleaned absolute
// paths. Equality counts as nesting, since a blob root that is the spool directory loses its contents
// just as surely as one below it. The comparison goes through filepath.Rel rather than a string
// prefix so that /tmp/dropshelf-blobs is not read as being inside /tmp/dropshelf, and a directory whose
// own name begins with two dots is not read as being outside it.
func withinDir(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Validate checks the configuration and reports every problem at once.
func Validate(c *Config) error {
	var ve ValidationErrors

	baseDomainOK := false
	if c.Server.BaseDomain == "" {
		ve.add("server.baseDomain is required")
	} else {
		baseDomainOK = true
		if strings.Contains(c.Server.BaseDomain, ":") {
			ve.add("server.baseDomain must not contain a port or scheme")
			baseDomainOK = false
		}
		if strings.Contains(c.Server.BaseDomain, "/") {
			ve.add("server.baseDomain must be a bare hostname")
			baseDomainOK = false
		}
	}
	if u, err := url.Parse(c.Server.PublicBaseURL); err != nil || u.Scheme == "" || u.Host == "" || !oneOf(u.Scheme, "http", "https") {
		ve.add("server.publicBaseURL must be an http or https URL, got %q", c.Server.PublicBaseURL)
	} else {
		if u.Path != "" && u.Path != "/" {
			ve.add("server.publicBaseURL must not have a path")
		}
		if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
			ve.add("server.publicBaseURL must not have a query or fragment")
		}
		// The router classifies a request by baseDomain, so a page served on the control host sends
		// Origin: scheme://baseDomain. A publicBaseURL on a different host would fail the CSRF check
		// on every write. Case is ignored, PublicOrigin lowercases the host.
		if baseDomainOK && !strings.EqualFold(u.Hostname(), c.Server.BaseDomain) {
			ve.add("server.publicBaseURL host %q must equal server.baseDomain %q", u.Hostname(), c.Server.BaseDomain)
		}
	}
	if c.Server.MetricsListen == "" {
		ve.add("server.metricsListen must not be empty; /metrics is never served on the main listener")
	}
	for _, cidr := range c.Server.TrustedProxies {
		if _, _, err := net.ParseCIDR(cidr); err != nil {
			ve.add("server.trustedProxies: %q is not a CIDR", cidr)
		}
	}
	if c.Server.Timeouts.ReadHeader.D() <= 0 {
		// net/http treats zero as no limit, which leaves the listener open to slowloris.
		ve.add("server.timeouts.readHeader must be positive")
	}
	if c.Server.Timeouts.Idle.D() <= 0 {
		ve.add("server.timeouts.idle must be positive")
	}
	if c.Server.Timeouts.Shutdown.D() <= 0 {
		ve.add("server.timeouts.shutdown must be positive")
	} else if c.Server.Timeouts.Default.D() > c.Server.Timeouts.Shutdown.D() {
		// On SIGTERM the listeners drain for timeouts.default and in-flight deploys drain for
		// timeouts.shutdown, side by side. A deploy request admitted just before the drain begins is
		// launched with the shutdown budget, so with that budget the shorter of the two there is a
		// window where a request whose body finishes spooling after it has lapsed, but still inside
		// the listener budget, is launched and cancelled the moment it starts. The client already
		// holds its 202, so it sees the deploy fail with "server shutting down", and for a first
		// deploy the drop is soft-deleted with it. Equal budgets are fine: no request can outlive the
		// listener drain and still be inside the deploy one.
		ve.add("server.timeouts.shutdown %s must be at least server.timeouts.default %s: in-flight deploys drain on the shutdown budget and the listeners drain on the default one, so a deploy admitted late in the drain would be launched and cancelled at once",
			c.Server.Timeouts.Shutdown, c.Server.Timeouts.Default)
	}

	// SQLite was a driver until the design of 2026-09-29 removed it. A configuration that still names
	// it, by driver or by a file: URL under any driver, is told so by name rather than left to a
	// driver that cannot parse a file path.
	if c.Database.Driver == "sqlite" || strings.HasPrefix(strings.ToLower(c.Database.URL), "file:") {
		ve.add("database.driver sqlite is no longer supported; dropshelf runs on Postgres, see https://dropshelf.ai/docs/self-host/install/requirements")
	} else if c.Database.Driver != "postgres" {
		ve.add("database.driver must be postgres, got %q", c.Database.Driver)
	}
	if c.Database.URL == "" {
		ve.add("database.url is required, for example postgres://user:pass@host/db?sslmode=require")
	} else if u, err := url.Parse(c.Database.URL); err != nil || u.Scheme == "" {
		// The value is deliberately not echoed, a keyword DSN carries the password in the clear.
		ve.add("database.url must be a URL with a scheme, such as postgres://host/db; keyword DSNs are not supported")
	}

	switch c.Storage.Driver {
	case "s3":
		if c.Storage.S3.Bucket == "" {
			ve.add("storage.s3.bucket is required when storage.driver is s3")
		}
		if !oneOf(c.Storage.S3.Checksums, "auto", "whenRequired", "whenSupported") {
			ve.add("storage.s3.checksums must be auto, whenRequired or whenSupported")
		}
	case "fs":
		if c.Storage.FS.Root == "" {
			ve.add("storage.fs.root is required when storage.driver is fs")
		}
	case "gcs":
		if c.Storage.GCS.Bucket == "" {
			ve.add("storage.gcs.bucket is required when storage.driver is gcs")
		}
	case "azure":
		if c.Storage.Azure.Container == "" {
			ve.add("storage.azure.container is required when storage.driver is azure")
		}
		// The endpoint is the full service URL, which names the account, as a connection string does.
		if c.Storage.Azure.Account == "" && c.Storage.Azure.ConnectionString == "" && c.Storage.Azure.Endpoint == "" {
			ve.add("storage.azure.account is required when storage.driver is azure and neither storage.azure.connectionString nor storage.azure.endpoint is set")
		}
	default:
		ve.add("storage.driver must be fs, s3, gcs or azure, got %q", c.Storage.Driver)
	}

	// storage.fs.root may not sit inside server.spoolDir. The spool is emptied at every startup, so a
	// blob root inside it would be deleted before the first request while the server still reports
	// itself ready. Only the fs driver keeps anything on this filesystem; postgres and s3 are
	// unaffected. The reverse nesting, a spool directory inside the blob root, is harmless, because
	// clearing it removes only the spool's own contents.
	if spool, ok := absPath(c.Server.SpoolDir); ok {
		if c.Storage.Driver == "fs" {
			if root, ok := absPath(c.Storage.FS.Root); ok && withinDir(spool, root) {
				ve.add("storage.fs.root %s is inside server.spoolDir %s: the spool directory is emptied at every startup, so every deployed file would be deleted before the first request while the server still reports itself ready. Put storage.fs.root outside the spool directory, or give server.spoolDir a directory of its own", root, spool)
			}
		}
	}

	switch c.Auth.Provider {
	case "oidc":
		if c.Auth.OIDC.Issuer == "" {
			ve.add("auth.oidc.issuer is required")
		}
		if c.Auth.OIDC.ClientID == "" {
			ve.add("auth.oidc.clientId is required")
		}
		if c.Auth.OIDC.ClientSecret == "" {
			ve.add("auth.oidc.clientSecret is required")
		}
		if !c.Auth.OIDC.RequireVerifiedEmail {
			ve.add("auth.oidc.requireVerifiedEmail false is no longer supported: a login whose address is unverified is always refused; for a provider that sends no email_verified claim, set auth.oidc.assumeEmailVerified instead")
		}
		if len(c.Auth.Session.Secrets) == 0 {
			ve.add("auth.session.secrets requires at least one secret when auth.provider is oidc")
		}
		for i, s := range c.Auth.Session.Secrets {
			if len(s) < 32 {
				ve.add("auth.session.secrets[%d] must be at least 32 bytes", i)
			}
		}
		if c.Auth.Session.TTL.D() <= 0 {
			ve.add("auth.session.ttl must be positive")
		}
	case "none":
	default:
		ve.add("auth.provider must be oidc or none, got %q", c.Auth.Provider)
	}

	if c.Deploy.MaxFiles <= 0 || c.Deploy.MaxZipBytes <= 0 || c.Deploy.MaxFileBytes <= 0 || c.Deploy.MaxTotalBytes <= 0 {
		ve.add("deploy limits must all be positive")
	}
	if c.Deploy.UploadConcurrency <= 0 || c.Deploy.MaxConcurrentDeploys <= 0 {
		ve.add("deploy.uploadConcurrency and deploy.maxConcurrentDeploys must be positive")
	}
	if c.Deploy.LeaseTTL.D() <= 0 {
		ve.add("deploy.leaseTTL must be positive")
	}
	// Zero is legitimate: it keeps no version besides the live one, and because the reaper's ranking
	// covers drafts too, it purges a draft a grace period after it finishes. Deliberate, and
	// the configuration reference says so to the operator who sets it. A
	// negative count is not: the claim query reads it as "rank > -1", which keeps nothing either but
	// says something the operator did not mean.
	if c.Deploy.KeepHistory < 0 {
		ve.add("deploy.keepHistory must be 0 or more")
	}
	if c.Deploy.KeepDrafts < 0 {
		ve.add("deploy.keepDrafts must be 0 or more")
	}
	// The file and the environment cannot produce a negative size, since Bytes refuses one; this
	// guards a Config built in code, where the quota check would read a negative limit as full.
	if c.Limits.MaxArchivedBytesPerUser < 0 {
		ve.add("limits.maxArchivedBytesPerUser must not be negative")
	}
	if c.Retention.ArchiveMaxAge != 0 && !wholeDays(c.Retention.ArchiveMaxAge.D()) {
		ve.add("retention.archiveMaxAge must be zero or a whole number of days")
	}
	if c.Limits.MaxLiveBytesPerUser < 0 {
		ve.add("limits.maxLiveBytesPerUser must not be negative")
	}

	// A cap of zero or less would refuse every comment, since the API admits a body of one byte to
	// the cap and nothing outside it.
	if c.Social.MaxCommentBytes <= 0 {
		ve.add("social.maxCommentBytes must be positive")
	}

	// Both profile caps are refusals at zero rather than "no limit": the avatar handler admits a body
	// up to the cap and nothing above it, and the bio handler the same, so a zero would make the
	// upload route and the bio route impossible to use rather than unbounded.
	if c.Profiles.MaxAvatarBytes <= 0 {
		ve.add("profiles.maxAvatarBytes must be positive")
	}
	if c.Profiles.MaxBioBytes <= 0 {
		ve.add("profiles.maxBioBytes must be positive")
	}

	validateConnectors(&c.Connectors, &ve)

	// The drop database's limits (site database design, section 11). Checked switched off too, so an operator who
	// turns the feature on meets a configuration that was validated on every start before.
	db := c.Platform.DB
	for name, v := range map[string]int{
		"maxCollectionsPerDrop": db.MaxCollectionsPerDrop, "maxDocsPerDrop": db.MaxDocsPerDrop,
		"maxDocsPerMemberPerDrop": db.MaxDocsPerMemberPerDrop, "writesPerMinutePerMember": db.WritesPerMinutePerMember,
		"maxSubscribersPerDrop": db.MaxSubscribersPerDrop, "maxSubscribersPerMember": db.MaxSubscribersPerMember,
		"maxSubscribers": db.MaxSubscribers,
	} {
		if v <= 0 {
			ve.add("platform.db.%s must be positive", name)
		}
	}
	if db.MaxDocBytes <= 0 || db.MaxDocBytes > Bytes(1<<20) {
		ve.add("platform.db.maxDocBytes must be between 1 byte and 1MB, got %s", db.MaxDocBytes)
	}
	if db.MaxBytesPerDrop <= 0 {
		ve.add("platform.db.maxBytesPerDrop must be positive")
	}
	if db.MaxImportBytes <= 0 {
		ve.add("platform.db.maxImportBytes must be positive")
	}
	assets := c.Platform.Assets
	if assets.MaxFileBytes < 1 {
		ve.add("platform.assets.maxFileBytes must be at least 1 byte")
	}
	if assets.MaxBytesPerDrop < 1 {
		ve.add("platform.assets.maxBytesPerDrop must be at least 1 byte")
	}
	if assets.MaxFileBytes > assets.MaxBytesPerDrop {
		ve.add("platform.assets.maxFileBytes must not exceed platform.assets.maxBytesPerDrop, got %s and %s", assets.MaxFileBytes, assets.MaxBytesPerDrop)
	}
	if assets.WritesPerMinutePerMember < 1 {
		ve.add("platform.assets.writesPerMinutePerMember must be at least 1")
	}
	if assets.Enabled && c.Server.Timeouts.Upload.D() <= 0 {
		// It is the one deadline on a file's body: without it a trickled body holds its reservation
		// for as long as the connection lives.
		ve.add("server.timeouts.upload must be positive when platform.assets.enabled is true")
	}
	if db.ReplayBufferBytes <= 0 {
		ve.add("platform.db.replayBufferBytes must be positive")
	}
	if hb := db.Heartbeat.D(); hb < 5*time.Second || hb > 5*time.Minute {
		ve.add("platform.db.heartbeat must be between 5s and 5m, got %s", db.Heartbeat)
	}
	if db.SubscriberQueue < 16 {
		ve.add("platform.db.subscriberQueue must be at least 16")
	}
	if int64(db.SubscriberQueue)*int64(db.MaxDocBytes) > 64<<20 {
		ve.add("platform.db.subscriberQueue times platform.db.maxDocBytes must not exceed 64MB: that product bounds one slow tab's memory")
	}
	if db.MaxDocsPerMemberPerDrop > db.MaxDocsPerDrop {
		ve.add("platform.db.maxDocsPerMemberPerDrop must not exceed platform.db.maxDocsPerDrop")
	}

	if !wholeDays(c.Retention.MaxCustom.D()) {
		ve.add("retention.maxCustom must be a whole number of days of at least 1d, got %s", c.Retention.MaxCustom)
	}
	if !wholeDays(c.Retention.Default.D()) {
		ve.add("retention.default must be a whole number of days of at least 1d, got %s", c.Retention.Default)
	} else if c.Retention.Default.D() > c.Retention.MaxCustom.D() {
		ve.add("retention.default %s exceeds retention.maxCustom %s", c.Retention.Default, c.Retention.MaxCustom)
	}
	for _, p := range c.Retention.Presets {
		if !wholeDays(p.D()) || p.D() > c.Retention.MaxCustom.D() {
			ve.add("retention.presets: %s must be a whole number of days in 1d..%s", p, c.Retention.MaxCustom)
		}
	}
	if c.Tokens.MaxTTL.D() <= 0 {
		ve.add("tokens.maxTTL must be positive")
	}
	// A zero defaultTTL is what a token gets when the request names no expiresIn, so it would mint a
	// token that has already expired and is refused by the very next request that presents it.
	if c.Tokens.DefaultTTL.D() <= 0 {
		ve.add("tokens.defaultTTL must be positive")
	}
	if c.Tokens.DefaultTTL.D() > c.Tokens.MaxTTL.D() {
		ve.add("tokens.defaultTTL exceeds tokens.maxTTL")
	}
	if c.Auth.Provider == "oidc" && c.Auth.OAuth.Enabled {
		validateOAuth(&c.Auth.OAuth, c.Tokens.MaxTTL.D(), &ve)
	}
	if b := c.Auth.BrowserLinks; c.BrowserLinksOn() {
		if d := b.TTL.D(); d < time.Minute || d > 24*time.Hour {
			ve.add("auth.browserLinks.ttl must be between 1m and 24h, got %s", b.TTL)
		}
		if d := b.SessionTTL.D(); d < 5*time.Minute || d > 24*time.Hour {
			ve.add("auth.browserLinks.sessionTTL must be between 5m and 24h, got %s", b.SessionTTL)
		}
	}

	if c.Cache.Dir == "" {
		ve.add("cache.dir is required: the object cache lives on disk, and the directory has to be a writable mount of its own")
	}
	if c.Cache.MaxBytes <= 0 || c.Cache.ManifestMaxBytes <= 0 || c.Cache.MaxObjectBytes <= 0 {
		ve.add("cache sizes must be positive")
	}
	if c.Cache.MaxObjectBytes > c.Cache.MaxBytes {
		ve.add("cache.maxObjectBytes must not exceed cache.maxBytes")
	}

	// cache.dir is emptied at every startup like the spool, and it is meant to be a volume of its own:
	// a cache sharing the spool's volume competes with uploads for the spool's size limit, which a
	// dedicated volume exists to prevent, and a cache under the fs blob root would be walked and
	// listed as objects. So it may not overlap the spool or the blob root in either direction.
	if cache, ok := absPath(c.Cache.Dir); ok {
		if spool, ok := absPath(c.Server.SpoolDir); ok && (withinDir(spool, cache) || withinDir(cache, spool)) {
			ve.add("cache.dir %s and server.spoolDir %s overlap: both directories are emptied at every startup and each needs a volume of its own, so that an upload can never fill the cache's disk or the reverse. Give cache.dir a directory outside the spool directory", cache, spool)
		}
		if c.Storage.Driver == "fs" {
			if root, ok := absPath(c.Storage.FS.Root); ok && (withinDir(cache, root) || withinDir(root, cache)) {
				ve.add("storage.fs.root %s and cache.dir %s overlap: the cache directory is emptied at every startup, so deployed files inside it would be deleted, and a cache inside the blob root would be listed as objects. Put cache.dir outside storage.fs.root", root, cache)
			}
		}
	}
	if c.Reaper.Interval.D() <= 0 {
		ve.add("reaper.interval must be positive")
	}
	if !oneOf(c.Log.Level, "debug", "info", "warn", "error") {
		ve.add("log.level must be debug, info, warn or error")
	}
	if !oneOf(c.Log.Format, "json", "text") {
		ve.add("log.format must be json or text")
	}

	if len(ve.Problems) > 0 {
		return &ve
	}
	return nil
}

// IsDev reports whether the public URL is plain http, which disables Secure cookies and their prefixes.
func (c *Config) IsDev() bool {
	u, err := url.Parse(c.Server.PublicBaseURL)
	return err == nil && u.Scheme == "http"
}

const redacted = "[redacted]"

// Redacted returns a deep copy with secrets replaced, for logging the effective configuration.
func (c *Config) Redacted() *Config {
	r := *c
	r.Server.TrustedProxies = append([]string(nil), c.Server.TrustedProxies...)
	r.Auth.OIDC.Scopes = append([]string(nil), c.Auth.OIDC.Scopes...)
	r.Auth.OIDC.AllowedEmailDomains = append([]string(nil), c.Auth.OIDC.AllowedEmailDomains...)
	r.Auth.Admins.Emails = append([]string(nil), c.Auth.Admins.Emails...)
	r.Auth.Admins.Claim.Values = append([]string(nil), c.Auth.Admins.Claim.Values...)
	r.Retention.Presets = append([]Duration(nil), c.Retention.Presets...)
	r.Slugs.Reserved = append([]string(nil), c.Slugs.Reserved...)
	r.Auth.OAuth.Clients = make([]OAuthClient, len(c.Auth.OAuth.Clients))
	for i, cl := range c.Auth.OAuth.Clients {
		cl.RedirectURIs = append([]string(nil), cl.RedirectURIs...)
		r.Auth.OAuth.Clients[i] = cl
	}
	if c.Auth.OIDC.ClientSecret != "" {
		r.Auth.OIDC.ClientSecret = redacted
	}
	if c.Storage.Azure.ConnectionString != "" {
		r.Storage.Azure.ConnectionString = redacted
	}
	r.Connectors.Secrets = make([]string, len(c.Connectors.Secrets))
	for i := range r.Connectors.Secrets {
		r.Connectors.Secrets[i] = redacted
	}
	r.Auth.Session.Secrets = make([]string, len(c.Auth.Session.Secrets))
	for i := range r.Auth.Session.Secrets {
		r.Auth.Session.Secrets[i] = redacted
	}
	if u, err := url.Parse(c.Database.URL); err == nil {
		scrubbed := false
		if u.User != nil {
			if _, has := u.User.Password(); has {
				u.User = url.UserPassword(u.User.Username(), redacted)
				scrubbed = true
			}
		}
		// libpq and pgx also accept the password as a query parameter.
		q, inQuery := u.Query(), false
		for _, k := range []string{"password", "sslpassword"} {
			if q.Has(k) {
				q.Set(k, redacted)
				inQuery = true
			}
		}
		if inQuery {
			u.RawQuery = q.Encode()
			scrubbed = true
		}
		if scrubbed {
			r.Database.URL = strings.ReplaceAll(u.String(), "%5Bredacted%5D", redacted)
		}
	}
	return &r
}

// validateConnectors checks connectors (design 2026-10-26 section 5). The limits are checked with the
// switch off too, so turning connectors on never meets a configuration no start ever checked.
func validateConnectors(c *ConnectorsConfig, ve *ValidationErrors) {
	if c.Enabled && len(c.Secrets) == 0 {
		ve.add("connectors.secrets needs at least one secret when connectors.enabled is true")
	}
	for i, s := range c.Secrets {
		if len(s) < connectorMinSecretBytes {
			ve.add("connectors.secrets[%d] is shorter than %d bytes", i, connectorMinSecretBytes)
		}
	}
	if c.CacheBytes <= 0 {
		ve.add("connectors.cacheBytes must be positive")
	}
	if c.RunsPerMinutePerDrop <= 0 {
		ve.add("connectors.runsPerMinutePerDrop must be positive")
	}
	d := c.Defaults
	if d.MaxRows <= 0 || d.MaxRows > ConnectorMaxRowsCeiling {
		ve.add("connectors.defaults.maxRows must be between 1 and %d, got %d", ConnectorMaxRowsCeiling, d.MaxRows)
	}
	if d.MaxBytes <= 0 || d.MaxBytes > ConnectorMaxBytesCeiling {
		ve.add("connectors.defaults.maxBytes must be between 1 byte and %s, got %s", ConnectorMaxBytesCeiling, d.MaxBytes)
	}
	if d.Timeout <= 0 || d.Timeout > ConnectorTimeoutCeiling {
		ve.add("connectors.defaults.timeout must be between 1s and %s, got %s", ConnectorTimeoutCeiling, d.Timeout)
	}
	if d.MaxConcurrent <= 0 || d.MaxConcurrent > ConnectorMaxConcurrentCeiling {
		ve.add("connectors.defaults.maxConcurrent must be between 1 and %d, got %d", ConnectorMaxConcurrentCeiling, d.MaxConcurrent)
	}
	if d.Cache <= 0 || d.MinCache <= 0 {
		ve.add("connectors.defaults.cache and connectors.defaults.minCache must be positive")
	} else if d.MinCache > d.Cache {
		ve.add("connectors.defaults.minCache (%s) must not exceed connectors.defaults.cache (%s)", d.MinCache, d.Cache)
	}
}

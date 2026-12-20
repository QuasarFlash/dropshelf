package config

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	slugName "github.com/dropshelf/dropshelf/internal/slug"
)

// Config is the whole dropshelf configuration. Field names are the YAML keys in camelCase.
type Config struct {
	// The listeners, the public addresses and the server's timeouts.
	Server ServerConfig `yaml:"server"`
	// The Postgres database that holds every record but the deployed files.
	Database DatabaseConfig `yaml:"database"`
	// The object store that holds deployed files, uploaded assets and profile pictures.
	Storage StorageConfig `yaml:"storage"`
	// How people sign in, who is an admin, and how sessions and agent sign-ins work.
	Auth AuthConfig `yaml:"auth"`
	// The size limits on one deploy, and how many earlier versions and drafts each drop keeps.
	Deploy DeployConfig `yaml:"deploy"`
	// What each member may own. Admins are exempt.
	Limits LimitsConfig `yaml:"limits"`
	// The lifetimes of personal access tokens.
	Tokens TokensConfig `yaml:"tokens"`
	// How long a new drop lives and which lifetimes members may choose.
	Retention RetentionConfig `yaml:"retention"`
	// Names no drop may take.
	Slugs SlugsConfig `yaml:"slugs"`
	// The limit on comments.
	Social SocialConfig `yaml:"social"`
	// Which drop visibilities the instance offers.
	Visibility VisibilityConfig `yaml:"visibility"`
	// The limits on what a member puts on their profile.
	Profiles ProfilesConfig `yaml:"profiles"`
	// The APIs a drop's own pages call: the drop database and uploaded assets. Each is off until
	// switched on.
	Platform PlatformConfig `yaml:"platform"`
	// Connectors, which let a drop read company data through a source an admin connects. Off until
	// switched on.
	Connectors ConnectorsConfig `yaml:"connectors"`
	// The drop host's object cache on disk and its manifest cache in memory.
	Cache CacheConfig `yaml:"cache"`
	// The background job that expires drops and purges what they leave behind.
	Reaper ReaperConfig `yaml:"reaper"`
	// The server's log output.
	Log LogConfig `yaml:"log"`
}

type ServerConfig struct {
	// The hostname drops are served under, with no scheme, port or path: drops live at
	// `<name>.<baseDomain>`. `publicBaseURL` must use the same host.
	BaseDomain string `yaml:"baseDomain"`
	// The http or https URL of the dashboard and API, with no path, query or fragment. Its host must
	// equal `baseDomain`, and it must be https wherever TLS is terminated in front of the server.
	PublicBaseURL string `yaml:"publicBaseURL"`
	// The address the main listener binds, which serves the dashboard, the API and every drop host.
	Listen string `yaml:"listen"`
	// The address `/metrics` is served on, which is never the main listener. It must not be empty.
	MetricsListen string `yaml:"metricsListen"`
	// Whether the metrics listener also serves Go's runtime profiles under `/debug/pprof/`. A heap
	// profile can hold secrets, so turn it on only where operators alone reach the metrics port.
	Pprof bool `yaml:"pprof"`
	// The CIDR ranges whose `X-Forwarded-For` header is honoured. Set it to the ingress controller's
	// pod range, or the logs record the proxy's address instead of the client's.
	TrustedProxies []string `yaml:"trustedProxies"`
	// The directory deploys and asset uploads are written to before they reach storage. It is emptied
	// at every startup, so it must not hold `storage.fs.root` or overlap `cache.dir`.
	SpoolDir string `yaml:"spoolDir"`
	// How long the server waits on clients, request bodies and its own shutdown.
	Timeouts TimeoutsConfig `yaml:"timeouts"`
}

type TimeoutsConfig struct {
	// How long a client may take to send a request's headers. It must be positive, because zero
	// means no limit and leaves the listener open to slowloris attacks.
	ReadHeader Duration `yaml:"readHeader"`
	// How long a kept-alive connection may sit idle between requests. It must be positive.
	Idle Duration `yaml:"idle"`
	// How long the body of a zip or file upload, a database import or an MCP tool call may take to
	// arrive. It must be positive when `platform.assets.enabled` is true.
	Upload Duration `yaml:"upload"`
	// The longest one request may wait on a deploy's status. A client that asks for longer gets this
	// long and polls again.
	LongPollMax Duration `yaml:"longPollMax"`
	// How long a request body may take to arrive on every route without a budget of its own, and how
	// long the listeners drain on shutdown.
	Default Duration `yaml:"default"`
	// How long in-flight deploys get to finish once the server is told to stop. It must be at least
	// `server.timeouts.default`.
	Shutdown Duration `yaml:"shutdown"` // how long in-flight deploys get to finish on SIGTERM; default 50s
}

type DatabaseConfig struct {
	// The database driver. `postgres` is the only one.
	Driver string `yaml:"driver"`
	// The Postgres connection URL, such as `postgres://user:pass@host/db?sslmode=require`; keyword
	// DSNs are refused. It carries a password, so set it in the environment or a Secret, not the file.
	URL string `yaml:"url"`
	// Whether each replica applies schema migrations at startup. Set it to `false` to run
	// `dropshelf-server migrate` as a job of its own instead.
	AutoMigrate bool `yaml:"autoMigrate"`
}

// StorageConfig picks one object store for the instance (design 2026-10-04 section 13.1). Only the
// chosen driver's block is read and validated; the others are ignored.
type StorageConfig struct {
	// Which object store to use: `s3`, `fs`, `gcs` or `azure`. Only the chosen driver's block is read.
	Driver string `yaml:"driver"` // fs, s3, gcs or azure
	// Amazon S3 or an S3-compatible store, read when `storage.driver` is `s3`.
	S3 S3Config `yaml:"s3"`
	// A directory on the server's own filesystem, read when `storage.driver` is `fs`.
	FS FSConfig `yaml:"fs"`
	// Google Cloud Storage, read when `storage.driver` is `gcs`. Credentials come from Application
	// Default Credentials.
	GCS GCSConfig `yaml:"gcs"`
	// Azure Blob Storage, read when `storage.driver` is `azure`. Credentials come from the Azure
	// default credential chain unless `connectionString` is set.
	Azure AzureConfig `yaml:"azure"`
}

// GCSConfig is the Google Cloud Storage driver. Credentials come from Application Default
// Credentials; Endpoint is for fake-gcs-server and turns authentication off.
type GCSConfig struct {
	// The bucket objects are stored in.
	Bucket string `yaml:"bucket"`
	// A path inside the bucket that every object is stored under, so the bucket can hold other data
	// too.
	Prefix string `yaml:"prefix"`
	// The URL of a storage emulator, such as fake-gcs-server. Setting it turns authentication off, so
	// leave it empty for Google Cloud Storage itself.
	Endpoint string `yaml:"endpoint"`
}

// AzureConfig is the Azure Blob driver. Credentials come from DefaultAzureCredential unless
// ConnectionString is set, which Azurite and clusters outside Azure use.
type AzureConfig struct {
	// The storage account name. It is required unless `connectionString` or `endpoint` is set, since
	// either one names the account.
	Account string `yaml:"account"`
	// The blob container objects are stored in.
	Container string `yaml:"container"`
	// A path inside the container that every object is stored under, so the container can hold other
	// data too.
	Prefix string `yaml:"prefix"`
	// The full https service URL, which names the account, for a sovereign cloud.
	Endpoint string `yaml:"endpoint"`
	// A connection string, for Azurite or a store reached without Entra ID; it replaces the default
	// credentials. It is a secret, so set it in the environment or a Secret, not the file.
	ConnectionString string `yaml:"connectionString"`
}

type S3Config struct {
	// The bucket objects are stored in. Credentials come from the AWS default chain: IRSA, instance
	// credentials, or `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY` in the environment.
	Bucket string `yaml:"bucket"`
	// The bucket's region.
	Region string `yaml:"region"`
	// The URL of an S3-compatible store, such as MinIO. Leave it empty for Amazon S3.
	Endpoint string `yaml:"endpoint"`
	// A path inside the bucket that every object is stored under, so the bucket can hold other data
	// too.
	Prefix string `yaml:"prefix"`
	// Whether to name the bucket in the URL path rather than in the hostname. MinIO needs `true`.
	ForcePathStyle bool `yaml:"forcePathStyle"`
	// When requests carry checksums: `auto`, `whenRequired` or `whenSupported`. `auto` is
	// `whenSupported` on Amazon S3 and `whenRequired` when `endpoint` is set, which keeps older
	// S3-compatible stores working.
	Checksums string `yaml:"checksums"`
}

type FSConfig struct {
	// The directory objects are stored in. It must not be inside `server.spoolDir` or overlap
	// `cache.dir`, because both are emptied at every startup.
	Root string `yaml:"root"`
}

type AuthConfig struct {
	// How people sign in: `oidc` through an identity provider, or `none`, where every request acts
	// as one local admin and every drop is open to anyone who can reach the server.
	Provider string `yaml:"provider"`
	// The OpenID Connect identity provider, read when `auth.provider` is `oidc`.
	OIDC OIDCConfig `yaml:"oidc"`
	// Who is an admin: a listed address, or a claim carrying a listed value. Either is enough, and it
	// is decided again at every sign-in.
	Admins AdminsConfig `yaml:"admins"`
	// The cookies that keep a person signed in to the dashboard and to drop hosts.
	Session SessionConfig `yaml:"session"`
	// The OAuth authorization server that MCP clients and the `dropshelf` CLI sign in through. It runs
	// only when `auth.provider` is `oidc`.
	OAuth OAuthConfig `yaml:"oauth"`
	// One-time links an agent asks for, from the `dropshelf` command or over MCP, that sign a browser
	// of its own in to one drop. They run only when `auth.provider` is `oidc`.
	BrowserLinks BrowserLinksConfig `yaml:"browserLinks"`
}

// BrowserLinksConfig is the one-time link that signs a browser in to one drop (design 2026-11-29).
type BrowserLinksConfig struct {
	// Whether members and their agents can ask for browser links. Switching it off also ends the
	// sessions links have opened. It is ignored when `auth.provider` is `none`.
	Enabled bool `yaml:"enabled"`
	// How long a link stays good if nobody opens it, from `1m` to `24h`. A link works once.
	TTL Duration `yaml:"ttl"`
	// How long the browser stays signed in to the drop once the link is opened, from `5m` to `24h`. It
	// is never renewed.
	SessionTTL Duration `yaml:"sessionTTL"`
}

// BrowserLinksOn reports whether browser links are served: switched on, on an instance where people
// sign in.
func (c *Config) BrowserLinksOn() bool {
	return c.Auth.Provider == "oidc" && c.Auth.BrowserLinks.Enabled
}

// OAuthConfig is the authorization server MCP clients sign in through (design 2026-10-03). It only
// runs with auth.provider oidc: it seals its codes with the session secrets, and none mode has none.
type OAuthConfig struct {
	// Whether MCP clients can sign in with OAuth. It is ignored when `auth.provider` is `none`.
	Enabled bool `yaml:"enabled"`
	// How long an access token issued through OAuth lasts before its app refreshes it, from `5m` to
	// `24h`.
	AccessTokenTTL Duration `yaml:"accessTokenTTL"`
	// How long a sign-in lasts without its app refreshing it. It may not exceed `tokens.maxTTL`, which
	// also ends every sign-in however often it refreshes.
	IdleTTL Duration `yaml:"idleTTL"` // a sign-in not refreshed for this long ends
	// The MCP clients allowed to sign in, each named by `id` or `idPrefix`. A list here replaces the
	// default rather than adding to it, and the `dropshelf` CLI is always allowed. Set it in the file.
	Clients []OAuthClient `yaml:"clients"`
}

// OAuthClient is one entry of the client allowlist. ID names one client by its metadata document's
// URL, and IDPrefix every document under a URL prefix. An ID entry with Name and RedirectURIs is
// pinned: its document is never fetched, for an instance with no way out to the internet.
type OAuthClient struct {
	// The https URL of one client's metadata document. Set either `id` or `idPrefix`, not both.
	ID string `yaml:"id"`
	// An https URL prefix ending in `/`: every client whose metadata document is under it may sign in.
	IDPrefix string `yaml:"idPrefix"`
	// The client's name, which pins an `id` entry so its metadata document is never fetched. Set it
	// together with `redirectURIs`, for an instance with no way out to the internet.
	Name string `yaml:"name"`
	// The redirect URIs of a pinned client: `http` to `localhost`, `127.0.0.1` or `[::1]` on any port,
	// or `https`. Set them together with `name`.
	RedirectURIs []string `yaml:"redirectURIs"`
}

// Pinned reports whether the entry carries its client's details instead of fetching them.
func (c OAuthClient) Pinned() bool { return c.Name != "" && len(c.RedirectURIs) > 0 }

type OIDCConfig struct {
	// The identity provider's issuer URL, whose `/.well-known/openid-configuration` document describes
	// it. Discovery runs at startup, and a failure stops the server.
	Issuer string `yaml:"issuer"`
	// The client ID registered with the identity provider, whose redirect URI is
	// `<publicBaseURL>/auth/callback`.
	ClientID string `yaml:"clientId"`
	// The client secret registered with the identity provider. Set it in the environment or a Secret,
	// not the file.
	ClientSecret string `yaml:"clientSecret"`
	// The scopes requested at sign-in. Keep `email`, because dropshelf identifies people by their
	// address.
	Scopes []string `yaml:"scopes"`
	// The email domains that may sign in, checked against the verified address. An empty list allows
	// any address.
	AllowedEmailDomains []string `yaml:"allowedEmailDomains"`
	// Must stay `true`: a sign-in whose address is unverified is always refused, and `false` stops the
	// server at startup.
	RequireVerifiedEmail bool `yaml:"requireVerifiedEmail"`
	// Counts an ID token with no `email_verified` claim as verified, for a directory that controls
	// every address it admits. A token whose claim is `false` is still refused.
	AssumeEmailVerified bool `yaml:"assumeEmailVerified"`
}

type AdminsConfig struct {
	// The addresses of people who are admins, matched without regard to case.
	Emails []string `yaml:"emails"`
	// An ID token claim that makes its bearer an admin when it carries one of the listed values.
	Claim ClaimConfig `yaml:"claim"`
}

type ClaimConfig struct {
	// The name of the ID token claim to read, exactly as the identity provider emits it. The claim may
	// be a string or a list of strings.
	Name string `yaml:"name"`
	// The claim values that make a person an admin. Any one of them is enough.
	Values []string `yaml:"values"`
}

type SessionConfig struct {
	// The keys that encrypt session cookies and OAuth codes, each at least 32 bytes. The first signs
	// and every one verifies, so rotation puts a new key first; set them in the environment or a
	// Secret, not the file.
	Secrets []string `yaml:"secrets"`
	// How long a sign-in to the dashboard and drop hosts lasts. It must be positive, and the cookie is
	// renewed once half of it has passed.
	TTL Duration `yaml:"ttl"`
}

type DeployConfig struct {
	// The largest zip a deploy may upload.
	MaxZipBytes Bytes `yaml:"maxZipBytes"`
	// The most files one deploy may contain.
	MaxFiles int `yaml:"maxFiles"`
	// The largest one file in a deploy may be, uncompressed.
	MaxFileBytes Bytes `yaml:"maxFileBytes"`
	// The largest all the files in a deploy may be together, uncompressed.
	MaxTotalBytes Bytes `yaml:"maxTotalBytes"`
	// How many files one deploy writes to storage at once.
	UploadConcurrency int `yaml:"uploadConcurrency"`
	// How many deploys one replica runs at once. Beyond it a deploy is refused with 503 and a
	// `Retry-After` header, and the client retries.
	MaxConcurrentDeploys int `yaml:"maxConcurrentDeploys"`
	// How long a running deploy's lease lasts without renewal. A replica that dies mid-deploy blocks
	// new deploys to that drop for about this long.
	LeaseTTL Duration `yaml:"leaseTTL"`
	// How long a version beyond the kept counts stays in storage after it stops being live or finishes
	// uploading, before its files are purged.
	SupersededGracePeriod Duration `yaml:"supersededGracePeriod"`
	// How many versions that were once live each drop keeps besides the live one, as rollback
	// targets. `0` keeps none.
	KeepHistory int `yaml:"keepHistory"`
	// How many drafts, versions that were never live, each drop keeps, counted apart from
	// `keepHistory`. `0` purges a draft once `supersededGracePeriod` has passed, which turns drafts off.
	KeepDrafts int `yaml:"keepDrafts"`
}

type LimitsConfig struct {
	// Maximum retained bytes per member in Archived, including versions, documents and assets. `0` means no limit.
	MaxArchivedBytesPerUser Bytes `yaml:"maxArchivedBytesPerUser"`
	// The most live drops one member may own. `0` means no limit.
	MaxDropsPerUser int `yaml:"maxDropsPerUser"`
	// The most bytes one member's live versions may hold across their drops, uploads in progress
	// included; kept versions and drafts do not count. `0` means no limit.
	MaxLiveBytesPerUser Bytes `yaml:"maxLiveBytesPerUser"` // the bytes of a member's live deploys; 0 is unlimited
}

type TokensConfig struct {
	// How long a personal access token lasts when its request names no lifetime. It must be positive
	// and at most `tokens.maxTTL`.
	DefaultTTL Duration `yaml:"defaultTTL"`
	// The longest a personal access token or an OAuth sign-in may last. A request for longer is
	// shortened to this, not refused.
	MaxTTL Duration `yaml:"maxTTL"`
}

type RetentionConfig struct {
	// How long to keep newly archived drops before deleting them, in whole days. `0` means no limit.
	ArchiveMaxAge Duration `yaml:"archiveMaxAge"`
	// How long a new drop lives before it expires, in whole days. It may not exceed
	// `retention.maxCustom`.
	Default Duration `yaml:"default"`
	// The lifetimes the dashboard offers as choices, in whole days, each at most
	// `retention.maxCustom`.
	Presets []Duration `yaml:"presets"`
	// The longest lifetime a member may choose, in whole days of at least `1d`.
	MaxCustom Duration `yaml:"maxCustom"`
	// Whether a member may keep a drop Forever, so it never expires.
	AllowForever bool `yaml:"allowForever"`
}

type SlugsConfig struct {
	// Names no drop may take. A list here replaces the default rather than adding to it.
	Reserved []string `yaml:"reserved"`
}

// SocialConfig bounds what members may write on each other's drops. MaxCommentBytes is a storage
// bound and so counts bytes rather than characters, which is what the API enforces and what
// GET /api/v1/instance reports.
type SocialConfig struct {
	// The largest a comment may be, in bytes rather than characters, after surrounding space is
	// trimmed. It must be positive.
	MaxCommentBytes int `yaml:"maxCommentBytes"`
}

// VisibilityConfig is what drop visibility an instance offers. AllowPrivate lets a drop be made
// private (design 2026-10-18 section 4). It is off by default in the release that adds private:
// that release reads private everywhere, and a replica of the release before, which reads it as
// restricted, never meets a private row while a rolling upgrade runs both. Turn it on once every
// replica runs this release (https://dropshelf.ai/docs/self-host/operate/upgrade).
type VisibilityConfig struct {
	// Whether a drop may be made private. Turn it on only once every replica runs a release that
	// knows private drops, because an older replica would open them to the drop's whole list.
	AllowPrivate bool `yaml:"allowPrivate"`
}

// ProfilesConfig bounds what a member may put on their own profile. Both are storage bounds and so
// count bytes: MaxAvatarBytes the object the upload writes, MaxBioBytes the trimmed text. The API
// enforces both and GET /api/v1/instance reports them, so the dashboard's own counters are these
// values rather than a second copy of them.
type ProfilesConfig struct {
	// The largest profile picture a member may upload. It must be positive.
	MaxAvatarBytes Bytes `yaml:"maxAvatarBytes"`
	// The largest a member's bio may be, in bytes rather than characters, after surrounding space is
	// trimmed. It must be positive.
	MaxBioBytes int `yaml:"maxBioBytes"`
}

// PlatformConfig switches and bounds the drop-facing platform APIs (site database design). Each
// capability is a block of its own with its own switch, so an instance that wants only hosting
// keeps every switch off and serves none of them.
type PlatformConfig struct {
	// The drop database: collections of documents a drop's pages read and write, with a change
	// stream. Every limit is checked at startup even while it is off.
	DB PlatformDBConfig `yaml:"db"`
	// Uploaded assets: files a drop's visitors upload, served from the drop's own address. Every limit
	// is checked at startup even while it is off.
	Assets PlatformAssetsConfig `yaml:"assets"`
}

// PlatformAssetsConfig is uploaded assets (design 2026-10-04 section 14). Every limit is validated whether
// or not the switch is on, as platform.db's are.
type PlatformAssetsConfig struct {
	// Whether every drop host serves `/_dropshelf/assets`. While it is off those routes answer 404.
	Enabled bool `yaml:"enabled"`
	// The largest one asset may be. It may not exceed `platform.assets.maxBytesPerDrop`, and a proxy
	// in front must accept request bodies this large.
	MaxFileBytes Bytes `yaml:"maxFileBytes"`
	// The most bytes of assets one drop may hold.
	MaxBytesPerDrop Bytes `yaml:"maxBytesPerDrop"`
	// How many asset uploads and deletes, counted together, one member may make per minute.
	WritesPerMinutePerMember int `yaml:"writesPerMinutePerMember"`
}

// PlatformDBConfig is the site database (design section 7). Every limit but Enabled is validated
// whether or not the switch is on, so turning the feature on never meets a configuration that was
// never checked. The subscriber limits are per replica, because subscriptions are connections.
type PlatformDBConfig struct {
	// Whether every drop host serves `/_dropshelf/db/{collection}` and its change stream. While it is
	// off those routes answer 404. The data lives in the instance's Postgres.
	Enabled bool `yaml:"enabled"`
	// The most collections one drop may have.
	MaxCollectionsPerDrop int `yaml:"maxCollectionsPerDrop"`
	// The most documents one drop may hold across its collections.
	MaxDocsPerDrop int `yaml:"maxDocsPerDrop"`
	// The most documents one member may own in one drop. It may not exceed
	// `platform.db.maxDocsPerDrop`.
	MaxDocsPerMemberPerDrop int `yaml:"maxDocsPerMemberPerDrop"`
	// The largest one document may be, at most `1MB`.
	MaxDocBytes Bytes `yaml:"maxDocBytes"`
	// The most bytes of documents one drop may hold.
	MaxBytesPerDrop Bytes `yaml:"maxBytesPerDrop"`
	// The largest body one import through the API may send.
	MaxImportBytes Bytes `yaml:"maxImportBytes"`
	// How many document writes one member may make per minute.
	WritesPerMinutePerMember int `yaml:"writesPerMinutePerMember"`
	// The most change streams one drop may have open on one replica.
	MaxSubscribersPerDrop int `yaml:"maxSubscribersPerDrop"`
	// The most change streams one member may have open in one drop on one replica.
	MaxSubscribersPerMember int `yaml:"maxSubscribersPerMember"`
	// The most change streams one replica holds open in all.
	MaxSubscribers int `yaml:"maxSubscribers"`
	// How often an idle change stream sends a keep-alive, so proxies do not close it. It must be
	// between `5s` and `5m`.
	Heartbeat Duration `yaml:"heartbeat"`
	// The memory one replica keeps of recent changes, so a stream that reconnects can catch up.
	ReplayBufferBytes Bytes `yaml:"replayBufferBytes"`
	// How many changes may wait for one slow stream before it is closed. It must be at least `16`,
	// and times `platform.db.maxDocBytes` it may not exceed `64MB`.
	SubscriberQueue int `yaml:"subscriberQueue"`
}

// ConnectorsConfig is connectors (design 2026-10-26 section 5): drops reading company data through
// sources an admin connects. Every limit is validated whether or not the switch is on, as
// platform.db's are. Secrets seal the sources' credentials and are separate from the session
// secrets, so rotating one never touches the other; the first seals, every one opens.
type ConnectorsConfig struct {
	// Whether drops may run queries against sources an admin connects. While it is off a deploy with
	// a queries file is refused and the query routes answer 404.
	Enabled bool `yaml:"enabled"`
	// The keys that seal the sources' credentials in the database, each at least 32 bytes; at least
	// one is required when connectors are on. The first seals and every one opens; set them in the
	// environment or a Secret, not the file.
	Secrets []string `yaml:"secrets"`
	// The memory each replica uses to cache query answers.
	CacheBytes Bytes `yaml:"cacheBytes"`
	// How many queries one drop may run against its sources per minute on one replica. Answers served
	// from the cache do not count.
	RunsPerMinutePerDrop int `yaml:"runsPerMinutePerDrop"`
	// Whether a query that a drop lists (`listed: true` in its queries file) can be found and asked by
	// members' agents, through the API and the MCP server. While it is off a query may still be marked
	// as listed, and nothing offers it.
	ListedQueries bool `yaml:"listedQueries"`
	// The settings a new source starts with. An admin changes them per source, never above 100,000
	// rows, `50MB`, a `5m` timeout or 32 connections.
	Defaults ConnectorDefaults `yaml:"defaults"`
	// Sources that are MCP servers.
	MCP ConnectorsMCPConfig `yaml:"mcp"`
}

// ConnectorsMCPConfig is the instance's settings for sources that are MCP servers.
type ConnectorsMCPConfig struct {
	// Whether an admin may connect an MCP server at an `http://` address. Off, a source's address
	// must be `https://`. Turn it on only for servers inside your own network that are served
	// without TLS: members' tokens are sent to the address as they are.
	AllowHTTP bool `yaml:"allowHTTP"`
}

// ConnectorDefaults is what a new source starts with; an admin changes them per source, within the
// ceilings in section 10.3.
type ConnectorDefaults struct {
	// How long a query's answer is cached. It must be positive and at least `minCache`.
	Cache Duration `yaml:"cache"`
	// The shortest cache time a drop's query may ask for. It must be positive and may not exceed
	// `cache`.
	MinCache Duration `yaml:"minCache"`
	// How long one query may run, at most `5m`.
	Timeout Duration `yaml:"timeout"`
	// The most rows one query may return, at most 100,000.
	MaxRows int `yaml:"maxRows"`
	// How many connections a source may open per replica, at most 32. They close after ten idle
	// minutes.
	MaxConcurrent int `yaml:"maxConcurrent"`
	// The largest answer one query may return, at most `50MB`.
	MaxBytes Bytes `yaml:"maxBytes"`
}

// The per-source ceilings (connectors design section 10.3): no default, and no admin, may set more.
const (
	ConnectorMaxRowsCeiling       = 100000
	ConnectorMaxBytesCeiling      = Bytes(50 << 20)
	ConnectorTimeoutCeiling       = Duration(5 * time.Minute)
	ConnectorMaxConcurrentCeiling = 32
	connectorMinSecretBytes       = 32
)

type CacheConfig struct {
	// The directory the object cache keeps its files in, on a writable volume of its own. It is
	// emptied at every startup and may not overlap `server.spoolDir` or `storage.fs.root`.
	Dir string `yaml:"dir"`
	// The most disk the object cache may use. Size it below the volume behind `cache.dir`.
	MaxBytes Bytes `yaml:"maxBytes"`
	// The largest object the cache keeps; a larger one streams from storage on every request. It may
	// not exceed `cache.maxBytes`.
	MaxObjectBytes Bytes `yaml:"maxObjectBytes"`
	// The memory the manifest cache may use, measured as the manifests' JSON. The parsed manifests
	// take up to 1.6 times that, so allow for it in the container's memory limit.
	ManifestMaxBytes Bytes `yaml:"manifestMaxBytes"`
}

type ReaperConfig struct {
	// How often the reaper runs: it expires drops whose retention has passed, purges versions beyond
	// the kept counts and fails deploys whose replica died.
	Interval Duration `yaml:"interval"`
}

type LogConfig struct {
	// The lowest level logged: `debug`, `info`, `warn` or `error`. Every change writes an event
	// record at `info`, so `warn` or `error` turns that history off.
	Level string `yaml:"level"`
	// The log line format: `json` or `text`.
	Format string `yaml:"format"`
}

func days(n int) Duration { return Duration(time.Duration(n) * 24 * time.Hour) }

// Default returns the built-in defaults from spec section 7. Required fields are empty.
func Default() *Config {
	return &Config{
		Server: ServerConfig{
			Listen:        ":8080",
			MetricsListen: ":9090",
			SpoolDir:      "/tmp/dropshelf",
			Timeouts: TimeoutsConfig{
				ReadHeader:  Duration(10 * time.Second),
				Idle:        Duration(120 * time.Second),
				Upload:      Duration(15 * time.Minute),
				LongPollMax: Duration(60 * time.Second),
				Default:     Duration(30 * time.Second),
				Shutdown:    Duration(50 * time.Second),
			},
		},
		Database: DatabaseConfig{Driver: "postgres", AutoMigrate: true},
		Storage: StorageConfig{
			Driver: "s3",
			S3:     S3Config{Region: "eu-north-1", Checksums: "auto"},
			FS:     FSConfig{Root: "/data/blobs"},
		},
		Auth: AuthConfig{
			Provider: "oidc",
			OIDC:     OIDCConfig{Scopes: []string{"openid", "profile", "email"}, RequireVerifiedEmail: true},
			Session:  SessionConfig{TTL: Duration(24 * time.Hour)},
			OAuth: OAuthConfig{Enabled: true, AccessTokenTTL: Duration(time.Hour), IdleTTL: days(30), Clients: []OAuthClient{
				{ID: "https://claude.ai/oauth/claude-code-client-metadata"},
				{IDPrefix: "https://chatgpt.com/oauth/codex/"},
			}},
			BrowserLinks: BrowserLinksConfig{Enabled: true, TTL: Duration(time.Hour), SessionTTL: Duration(time.Hour)},
		},
		Deploy: DeployConfig{
			MaxZipBytes:           Bytes(100 << 20),
			MaxFiles:              5000,
			MaxFileBytes:          Bytes(25 << 20),
			MaxTotalBytes:         Bytes(500 << 20),
			UploadConcurrency:     16,
			MaxConcurrentDeploys:  4,
			LeaseTTL:              Duration(2 * time.Minute),
			SupersededGracePeriod: Duration(60 * time.Second),
			KeepHistory:           5,
			KeepDrafts:            5,
		},
		Limits: LimitsConfig{MaxDropsPerUser: 100},
		Tokens: TokensConfig{DefaultTTL: days(90), MaxTTL: days(365)},
		Retention: RetentionConfig{
			Default:      days(30),
			Presets:      []Duration{days(1), days(7), days(30)},
			MaxCustom:    days(365),
			AllowForever: true,
		},
		Social:   SocialConfig{MaxCommentBytes: 4096},
		Profiles: ProfilesConfig{MaxAvatarBytes: Bytes(2 << 20), MaxBioBytes: 1024},
		Platform: PlatformConfig{DB: PlatformDBConfig{
			MaxCollectionsPerDrop: 50, MaxDocsPerDrop: 20000, MaxDocsPerMemberPerDrop: 5000,
			MaxDocBytes: Bytes(64 << 10), MaxBytesPerDrop: Bytes(64 << 20), MaxImportBytes: Bytes(16 << 20), WritesPerMinutePerMember: 300,
			MaxSubscribersPerDrop: 500, MaxSubscribersPerMember: 20, MaxSubscribers: 5000,
			Heartbeat: Duration(25 * time.Second), ReplayBufferBytes: Bytes(32 << 20), SubscriberQueue: 256,
		},
			Assets: PlatformAssetsConfig{MaxFileBytes: Bytes(25 << 20), MaxBytesPerDrop: Bytes(500 << 20), WritesPerMinutePerMember: 30}},
		Connectors: ConnectorsConfig{CacheBytes: Bytes(64 << 20), RunsPerMinutePerDrop: 120, ListedQueries: true, Defaults: ConnectorDefaults{
			Cache: Duration(15 * time.Minute), MinCache: Duration(time.Minute), Timeout: Duration(30 * time.Second),
			MaxRows: 10000, MaxConcurrent: 4, MaxBytes: Bytes(5 << 20)}},
		Slugs: SlugsConfig{Reserved: []string{
			"www", "api", "admin", "mail", "static", "assets", "docs", "status", "auth", "login", "logout",
			"signin", "sso", "oauth", "account", "accounts", "secure", "security", "password", "mcp", "cli",
			"dropshelf", "help", "support", "it", "hr",
		}},
		// The object cache lives on disk under Dir, so MaxBytes is disk and 1GB is what is safe on any
		// machine the binary runs on; the Helm chart sets the production value against its
		// volume. MaxObjectBytes is the threshold above which an object streams from the bucket
		// uncached, and with a local file behind the cache it can sit far above the 5MB the heap cache
		// allowed. The manifest cache stays in memory: ManifestMaxBytes bounds the JSON as fetched,
		// but what the cache retains is the parsed manifest, which measures 1.3 to 1.6 times its own
		// encoding; at 64MB a full manifest cache was 84 to 100 MiB of heap, and 40MB is the largest
		// round number that fits a 512 MiB container beside everything else.
		Cache:  CacheConfig{Dir: "/var/cache/dropshelf", MaxBytes: Bytes(1 << 30), MaxObjectBytes: Bytes(64 << 20), ManifestMaxBytes: Bytes(40 << 20)},
		Reaper: ReaperConfig{Interval: Duration(60 * time.Second)},
		Log:    LogConfig{Level: "info", Format: "json"},
	}
}

// isDefaultPort reports whether port is the scheme's default, which browsers leave out of an origin.
func isDefaultPort(scheme, port string) bool {
	return (scheme == "http" && port == "80") || (scheme == "https" && port == "443")
}

// originOf serialises an origin the way a browser does: lowercase scheme and host, and the port
// only when it is not the scheme's default. host is a bare hostname, without brackets or a port.
func originOf(scheme, host, port string) string {
	scheme, host = strings.ToLower(scheme), strings.ToLower(host)
	if strings.Contains(host, ":") { // an IPv6 literal, which url.Hostname strips the brackets from
		host = "[" + host + "]"
	}
	if port != "" && !isDefaultPort(scheme, port) {
		host += ":" + port
	}
	return scheme + "://" + host
}

// PublicOrigin returns the origin of PublicBaseURL in the exact form a browser puts in the Origin
// header, since the CSRF check compares the two for equality: HTTPS://Drop.Example.COM and
// https://drop.example.com:443 both become https://drop.example.com.
func (s ServerConfig) PublicOrigin() string {
	u, err := url.Parse(s.PublicBaseURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return originOf(u.Scheme, u.Hostname(), u.Port())
}

// DropURL returns the public URL for a slug, e.g. https://foo.drop.example.com or http://foo.drop.localhost:8080.
// It is normalised like PublicOrigin, so a drop link never carries a default port or an uppercase host.
func (s ServerConfig) DropURL(slug string) string {
	u, err := url.Parse(s.PublicBaseURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return originOf(u.Scheme, slug+"."+s.BaseDomain, u.Port())
}

// dnsLabelMax is the longest a single DNS label may be, which is the whole of the constraint on a
// preview host: "v<n>--<slug>" is one label, so that it stays inside the single-label wildcard the
// certificate and the ingress carry.
const dnsLabelMax = 63

// previewVersionMax is the largest version a preview address can name. It is the other half of
// slug.MaxLen: "v" plus seven digits is eight characters, the separator is two, and a slug is at
// most 53, which is a DNS label exactly. Ten million deploys of one drop is unreachable in practice;
// the bound exists so the slug limit can be fixed rather than shrinking as a drop ages.
const previewVersionMax = 9999999

// PreviewURL returns the address one version is served at, e.g.
// https://v7--foo.drop.example.com. A version has an address of its own so that a drop's own address
// never has to carry which version a particular person is looking at.
//
// The separator is "--" because internal/slug forbids it inside a slug, so a preview host can never
// collide with a drop and the router can split the label unambiguously.
//
// It returns "" when no address can be built, and the caller then omits previewUrl for that version,
// the same as it does for a version whose objects have been purged.
func (s ServerConfig) PreviewURL(slug string, version int) string {
	u, err := url.Parse(s.PublicBaseURL)
	if err != nil || u.Scheme == "" || u.Host == "" || slug == "" {
		return ""
	}
	if version < 1 || version > previewVersionMax {
		return ""
	}
	// The slug is held to its own rule rather than to the assembled length. Checking only the label
	// would let a 54-character slug through at v1, where the label is 58 and fits, and then refuse
	// the same drop at v10000 -- a ceiling that shrinks as a drop ages, which is the exact defect
	// the fixed reservation exists to remove. slugName is an alias because "slug" is the parameter.
	if slugName.Validate(slug) != nil {
		return ""
	}
	label := "v" + strconv.Itoa(version) + "--" + slug
	// Unreachable given the two checks above, and kept as the statement of what they are for: the
	// reservation is what makes this true, so if either bound is ever loosened this is what fails.
	if len(label) > dnsLabelMax {
		return ""
	}
	return originOf(u.Scheme, label+"."+s.BaseDomain, u.Port())
}

var envRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?::-([^}]*))?\}`)

// expand replaces ${VAR} and ${VAR:-default}. A reference to an unset variable without a default is an error.
func expand(text []byte, lookupEnv func(string) (string, bool)) ([]byte, error) {
	var missing []string
	out := envRef.ReplaceAllFunc(text, func(m []byte) []byte {
		sub := envRef.FindSubmatch(m)
		name, def := string(sub[1]), sub[2]
		if v, ok := lookupEnv(name); ok {
			return []byte(v)
		}
		if def != nil {
			return def
		}
		missing = append(missing, name)
		return m
	})
	if len(missing) > 0 {
		return nil, problem(ProblemUnsetEnv, fmt.Errorf("config: unset environment variables referenced: %s", strings.Join(missing, ", ")))
	}
	return out, nil
}

// Parse decodes YAML text over the defaults, expands ${VAR} references, applies env overrides and validates.
func Parse(text []byte, lookupEnv func(string) (string, bool)) (*Config, error) {
	expanded, err := expand(text, lookupEnv)
	if err != nil {
		return nil, err
	}
	if err := checkRenamed(expanded, lookupEnv); err != nil {
		return nil, problem(ProblemRenamed, err)
	}
	c := Default()
	dec := yaml.NewDecoder(strings.NewReader(string(expanded)))
	dec.KnownFields(true)
	if err := dec.Decode(c); err != nil && !errors.Is(err, io.EOF) {
		return nil, problem(ProblemParse, fmt.Errorf("config: %w", err))
	}
	if err := applyEnv(c, lookupEnv); err != nil {
		return nil, problem(ProblemEnvValue, err)
	}
	if err := Validate(c); err != nil {
		return nil, err
	}
	return c, nil
}

// Load reads the file at path and parses it. An empty path means defaults plus env only.
func Load(path string, lookupEnv func(string) (string, bool)) (*Config, error) {
	var text []byte
	if path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, problem(ProblemRead, fmt.Errorf("config: read %s: %w", path, err))
		}
		text = b
	}
	return Parse(text, lookupEnv)
}

// applyEnv and Validate are implemented in env.go and validate.go.

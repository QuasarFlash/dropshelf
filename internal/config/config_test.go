package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func noEnv(string) (string, bool) { return "", false }

func envMap(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func TestDefaults(t *testing.T) {
	c := Default()
	require.Equal(t, ":8080", c.Server.Listen)
	require.Equal(t, ":9090", c.Server.MetricsListen)
	require.Equal(t, "postgres", c.Database.Driver)
	require.Empty(t, c.Database.URL, "there is no default database")
	require.Equal(t, "oidc", c.Auth.Provider, "open access is never the default")
	require.Equal(t, Bytes(100<<20), c.Deploy.MaxZipBytes)
	require.Equal(t, Bytes(500<<20), c.Deploy.MaxTotalBytes)
	require.Equal(t, 4, c.Deploy.MaxConcurrentDeploys)
	require.Equal(t, 2*time.Minute, c.Deploy.LeaseTTL.D())
	require.Equal(t, "30d", c.Retention.Default.String())
	require.Equal(t, Bytes(1<<30), c.Cache.MaxBytes)
	require.Equal(t, Bytes(40<<20), c.Cache.ManifestMaxBytes, "the manifest cache stays inside the memory budget")
	require.Contains(t, c.Slugs.Reserved, "login")
	require.Equal(t, 100, c.Limits.MaxDropsPerUser)
}

func TestParseMinimalFile(t *testing.T) {
	yaml := `
server:
  baseDomain: drop.example.com
  publicBaseURL: https://drop.example.com
database: { url: "postgres://dropshelf@localhost/dropshelf" }
storage: { driver: fs }
auth: { provider: none }
`
	c, err := Parse([]byte(yaml), noEnv)
	require.NoError(t, err)
	require.Equal(t, "drop.example.com", c.Server.BaseDomain)
	require.Equal(t, "https://drop.example.com", c.Server.PublicOrigin())
	require.Equal(t, ":8080", c.Server.Listen, "defaults survive partial files")
	require.Equal(t, 5, c.Deploy.KeepHistory, "an instance that never names keepHistory keeps five versions per drop")
}

// keepHistory is read straight by the reaper's claim, so the value a file names has to be the value
// an instance runs with, and 0 has to survive the parse rather than be read as "unset, use 5".
func TestParseKeepHistory(t *testing.T) {
	head := "server:\n  baseDomain: drop.example.com\n  publicBaseURL: https://drop.example.com\ndatabase: { url: \"postgres://dropshelf@localhost/dropshelf\" }\nstorage: { driver: fs }\nauth: { provider: none }\n"
	c, err := Parse([]byte(head+"deploy: { keepHistory: 12 }\n"), noEnv)
	require.NoError(t, err)
	require.Equal(t, 12, c.Deploy.KeepHistory)

	c, err = Parse([]byte(head+"deploy: { keepHistory: 0 }\n"), noEnv)
	require.NoError(t, err)
	require.Equal(t, 0, c.Deploy.KeepHistory, "zero is a count the file named, not an absent value")

	_, err = Parse([]byte(head+"deploy: { keepHistory: -1 }\n"), noEnv)
	require.ErrorContains(t, err, "deploy.keepHistory must be 0 or more")
}

// limits.maxLiveBytesPerUser is the storage quota beside the drop cap: unlimited unless named, in
// the same binary units every other size in the file reads, and from the environment as well.
func TestParseMaxLiveBytesPerUser(t *testing.T) {
	head := "server:\n  baseDomain: drop.example.com\n  publicBaseURL: https://drop.example.com\ndatabase: { url: \"postgres://dropshelf@localhost/dropshelf\" }\nstorage: { driver: fs }\nauth: { provider: none }\n"
	c, err := Parse([]byte(head), noEnv)
	require.NoError(t, err)
	require.Zero(t, c.Limits.MaxLiveBytesPerUser, "unlimited unless named")
	c, err = Parse([]byte(head+"limits: { maxLiveBytesPerUser: 5GB }\n"), noEnv)
	require.NoError(t, err)
	require.Equal(t, Bytes(5<<30), c.Limits.MaxLiveBytesPerUser)
	require.Equal(t, 100, c.Limits.MaxDropsPerUser, "naming one limit keeps the other's default")
	_, err = Parse([]byte(head+"limits: { maxLiveBytesPerUser: -1 }\n"), noEnv)
	require.Error(t, err)
	c, err = Parse([]byte(head), func(k string) (string, bool) {
		if k == "DROPSHELF_LIMITS_MAX_LIVE_BYTES_PER_USER" {
			return "1GB", true
		}
		return "", false
	})
	require.NoError(t, err)
	require.Equal(t, Bytes(1<<30), c.Limits.MaxLiveBytesPerUser)

	// The file and the environment cannot produce a negative size, so the rule is for a Config built
	// in code.
	c = Default()
	c.Server.BaseDomain, c.Server.PublicBaseURL, c.Auth.Provider, c.Storage.Driver = "drop.example.com", "https://drop.example.com", "none", "fs"
	c.Database.URL = "postgres://dropshelf@localhost/dropshelf"
	require.NoError(t, Validate(c))
	c.Limits.MaxLiveBytesPerUser = -1
	require.ErrorContains(t, Validate(c), "limits.maxLiveBytesPerUser must not be negative")
}

func TestDropURL(t *testing.T) {
	prod := ServerConfig{BaseDomain: "drop.example.com", PublicBaseURL: "https://drop.example.com"}
	require.Equal(t, "https://foo.drop.example.com", prod.DropURL("foo"))
	dev := ServerConfig{BaseDomain: "drop.localhost", PublicBaseURL: "http://drop.localhost:8080"}
	require.Equal(t, "http://foo.drop.localhost:8080", dev.DropURL("foo"), "the public port carries over")
}

func TestDropURLIsNormalised(t *testing.T) {
	shouty := ServerConfig{BaseDomain: "Drop.Example.COM", PublicBaseURL: "HTTPS://Drop.Example.COM:443"}
	require.Equal(t, "https://foo.drop.example.com", shouty.DropURL("foo"), "no uppercase and no default port")
	require.Equal(t, "", ServerConfig{BaseDomain: "drop.example.com"}.DropURL("foo"), "no public URL, no drop URL")
}

// PublicOrigin is compared for equality against the browser's Origin header, which is always a
// lowercase host with the scheme's default port left out.
func TestPublicOriginMatchesBrowserSerialisation(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"https://drop.example.com", "https://drop.example.com"},
		{"HTTPS://Drop.Example.COM", "https://drop.example.com"},
		{"https://drop.example.com:443", "https://drop.example.com"},
		{"http://drop.localhost:80", "http://drop.localhost"},
		{"https://drop.example.com:8443", "https://drop.example.com:8443"},
		{"http://drop.localhost:8080", "http://drop.localhost:8080"},
		{"", ""},
		{"://nope", ""},
	} {
		require.Equal(t, tc.want, ServerConfig{PublicBaseURL: tc.raw}.PublicOrigin(), tc.raw)
	}
}

func TestParseExpandsEnvReferences(t *testing.T) {
	yaml := `
server:
  baseDomain: drop.example.com
  publicBaseURL: https://drop.example.com
database:
  url: ${DROPSHELF_DATABASE_URL}
storage:
  driver: fs
  s3:
    region: ${MISSING_REGION:-eu-north-1}
auth: { provider: none }
`
	c, err := Parse([]byte(yaml), envMap(map[string]string{"DROPSHELF_DATABASE_URL": "postgres://db.example.com/x"}))
	require.NoError(t, err)
	require.Equal(t, "postgres://db.example.com/x", c.Database.URL)
	require.Equal(t, "eu-north-1", c.Storage.S3.Region)
}

func TestParseMissingEnvReferenceIsAnError(t *testing.T) {
	yaml := "server:\n  baseDomain: drop.example.com\n  publicBaseURL: https://drop.example.com\nstorage: { driver: fs }\nauth: { provider: none }\ndatabase:\n  url: ${NOPE}\n"
	_, err := Parse([]byte(yaml), noEnv)
	require.ErrorContains(t, err, "NOPE")
}

func TestLoadReadsFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(p, []byte("server:\n  baseDomain: drop.example.com\n  publicBaseURL: https://drop.example.com\ndatabase: { url: \"postgres://dropshelf@localhost/dropshelf\" }\nstorage: { driver: fs }\nauth: { provider: none }\n"), 0o600))
	c, err := Load(p, noEnv)
	require.NoError(t, err)
	require.Equal(t, "drop.example.com", c.Server.BaseDomain)
}

// TestPreviewURL pins the address a single version is served at. It is one label, "v<n>--<slug>",
// because that is what keeps it inside the single-label wildcard the certificate and the ingress
// carry; a second label would need a second wildcard, which TLS does not have.
func TestPreviewURL(t *testing.T) {
	s := ServerConfig{PublicBaseURL: "https://drop.example.com", BaseDomain: "drop.example.com"}
	require.Equal(t, "https://v7--foo.drop.example.com", s.PreviewURL("foo", 7))
	require.Equal(t, "https://v1--foo.drop.example.com", s.PreviewURL("foo", 1))

	// The port follows the instance, the same way DropURL's does, so a shifted stack still agrees
	// with itself.
	dev := ServerConfig{PublicBaseURL: "http://drop.localhost:8080", BaseDomain: "drop.localhost"}
	require.Equal(t, "http://v7--foo.drop.localhost:8080", dev.PreviewURL("foo", 7))

	// The budget: v plus seven digits is eight characters, and a 53-character slug then fills the
	// label exactly. One more of either has no address rather than an address that will not resolve.
	longest := strings.Repeat("a", 53)
	got := s.PreviewURL(longest, 9999999)
	require.NotEmpty(t, got)
	label := strings.Split(strings.TrimPrefix(got, "https://"), ".")[0]
	require.Len(t, label, 63, "the reservation is exact")
	// One character past the slug limit has no address at ANY version, including the ones where the
	// assembled label would still have fitted. The reservation is fixed, not a function of the
	// version currently being asked for.
	require.Empty(t, s.PreviewURL(strings.Repeat("a", 54), 1), "a slug past the limit has no address")
	require.Empty(t, s.PreviewURL(strings.Repeat("a", 54), 9999999))
	require.Empty(t, s.PreviewURL("Foo", 1), "and the slug rule is the slug rule, not just a length")
	require.Empty(t, s.PreviewURL("foo", 10000000), "past the version budget")
	require.Empty(t, s.PreviewURL("foo", 0), "versions count from one")
	require.Empty(t, s.PreviewURL("foo", -1))
	require.Empty(t, s.PreviewURL("", 1))

	// Nothing to build an address from is not an address.
	require.Empty(t, ServerConfig{PublicBaseURL: "", BaseDomain: "drop.example.com"}.PreviewURL("foo", 1))
}

func TestListedQueriesAreOnUnlessSwitchedOff(t *testing.T) {
	const base = "server:\n  baseDomain: drop.example.com\n  publicBaseURL: https://drop.example.com\ndatabase: { url: \"postgres://dropshelf@localhost/dropshelf\" }\nstorage: { driver: fs }\nauth: { provider: none }\n"
	c, err := Parse([]byte(base), noEnv)
	require.NoError(t, err)
	require.True(t, c.Connectors.ListedQueries, "a file that does not name it leaves it on")
	c, err = Parse([]byte(base+"connectors: { listedQueries: false }\n"), noEnv)
	require.NoError(t, err)
	require.False(t, c.Connectors.ListedQueries)
}

func TestArchiveLifecycleConfig(t *testing.T) {
	c := Default()
	require.Zero(t, c.Retention.ArchiveMaxAge)
	require.Zero(t, c.Limits.MaxArchivedBytesPerUser)
	c.Retention.ArchiveMaxAge = Duration(time.Hour)
	c.Limits.MaxArchivedBytesPerUser = -1
	err := Validate(c)
	require.ErrorContains(t, err, "retention.archiveMaxAge")
	require.ErrorContains(t, err, "limits.maxArchivedBytesPerUser")
}

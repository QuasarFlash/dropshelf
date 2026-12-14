package config

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestProblemKeys(t *testing.T) {
	c := valid()
	c.Server.PublicBaseURL = "not a url"
	c.Server.TrustedProxies = []string{"mark-not-a-cidr"}
	c.Storage.Driver = "fs"
	c.Storage.FS.Root = ""
	err := Validate(c)
	require.Error(t, err)
	require.Equal(t, []string{"server.publicBaseURL", "server.trustedProxies", "storage.fs.root"}, ProblemKeys(err))
	require.Nil(t, ProblemKeys(errors.New("config: something else")))
}

func TestProblemKeysDropIndexesAndRepeats(t *testing.T) {
	err := &ValidationErrors{Problems: []string{
		`auth.session.secrets[0] must be at least 32 bytes`,
		`auth.session.secrets[1] must be at least 32 bytes`,
		`auth.oauth.clients[2].redirectURIs: "https://mark.example" is not absolute`,
		`deploy limits must all be positive`,
	}}
	require.Equal(t, []string{"auth.session.secrets", "auth.oauth.clients.redirectURIs", "deploy"}, ProblemKeys(err))
}

func TestProblemKeysNeverPassOnSomethingThatIsNotAKey(t *testing.T) {
	err := &ValidationErrors{Problems: []string{`"mark-value" is wrong`, `https://mark.example is wrong`, ``,
		`mark.example.com is wrong`, `customer.example is wrong`, `server.mark is wrong`}}
	require.Equal(t, []string{"a setting"}, ProblemKeys(err))
}

func TestProblemKeysKnowSectionsAndListFields(t *testing.T) {
	err := &ValidationErrors{Problems: []string{`cache sizes must be positive`, `platform.db.maxDocsPerDrop must be positive`,
		`auth.oauth.clients[0].idPrefix "x" must end in /`}}
	require.Equal(t, []string{"cache", "platform.db.maxDocsPerDrop", "auth.oauth.clients.idPrefix"}, ProblemKeys(err))
}

// TestEveryValidationMessageStartsWithItsKey is what lets ProblemKeys take a problem's first word:
// a message that starts with anything else fails here rather than printing "a setting".
func TestEveryValidationMessageStartsWithItsKey(t *testing.T) {
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	call := regexp.MustCompile(`ve\.add\("([^"]*)"`)
	key := regexp.MustCompile(`^[a-z][A-Za-z0-9]*(\.[A-Za-z0-9]+)*$`)
	n := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		require.NoError(t, err)
		for _, m := range call.FindAllStringSubmatch(string(src), -1) {
			n++
			// The only verbs before the first space are a client's position and a key's own name,
			// which the code supplies.
			format := strings.NewReplacer("%s", "auth.oauth.clients[0]", "%d", "0").Replace(m[1])
			first := keyOf(format)
			require.Regexp(t, key, first, "%s: %q does not start with a setting's key", f, m[1])
			if !strings.Contains(m[1][:strings.IndexAny(m[1]+" ", " ")], "%") {
				require.True(t, knownKey(first), "%s: %q starts with %q, which is not a setting", f, m[1], first)
			}
		}
	}
	require.Greater(t, n, 80)
}

func TestProblemKeysNeverQuoteAValue(t *testing.T) {
	c := valid()
	c.Server.BaseDomain = "mark-domain.example:1"
	c.Server.PublicBaseURL = "ftp://mark-url.example/x?y"
	c.Server.TrustedProxies = []string{"mark-proxy"}
	c.Storage.Driver = "fs"
	c.Storage.FS.Root = "/mark-path"
	c.Server.SpoolDir = "/mark-path/spool"
	c.Database.URL = "mark-db"
	c.Auth.Provider = "oidc"
	c.Auth.Session.Secrets = []string{"mark-secret"}
	err := Validate(c)
	require.Error(t, err)
	require.Contains(t, err.Error(), "mark", "the fixture must reach the messages")
	for _, k := range ProblemKeys(err) {
		require.NotContains(t, k, "mark")
	}
}

func TestKindOf(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, []byte(text), 0o600))
		return p
	}
	good := "server:\n  baseDomain: drop.example.com\n  publicBaseURL: https://drop.example.com\ndatabase: { url: \"postgres://h/db\" }\nstorage: { driver: fs, fs: { root: /srv } }\nauth: { provider: none }\n"
	env := func(kv ...string) func(string) (string, bool) {
		return func(k string) (string, bool) {
			for i := 0; i < len(kv); i += 2 {
				if kv[i] == k {
					return kv[i+1], true
				}
			}
			return "", false
		}
	}
	load := func(path string, lookup func(string) (string, bool)) error {
		_, err := Load(path, lookup)
		require.Error(t, err)
		return err
	}
	require.Equal(t, ProblemValidation, KindOf(load(write("v.yaml", "server: { baseDomain: x }\n"), noEnv)))
	require.Equal(t, ProblemUnsetEnv, KindOf(load(write("u.yaml", good+"cache: { dir: ${NOPE} }\n"), noEnv)))
	require.Equal(t, ProblemRenamed, KindOf(load(write("r.yaml", good), env(EnvName("platform", "files", "writesPerMinutePerMember"), "3"))))
	require.Equal(t, ProblemParse, KindOf(load(write("p.yaml", "server: [\n"), noEnv)))
	require.Equal(t, ProblemParse, KindOf(load(write("f.yaml", good+"nope: 1\n"), noEnv)))
	require.Equal(t, ProblemEnvValue, KindOf(load(write("e.yaml", good), env(EnvName("deploy", "maxFiles"), "mark-not-a-number"))))
	require.Equal(t, ProblemRead, KindOf(load(filepath.Join(dir, "missing.yaml"), noEnv)))
}

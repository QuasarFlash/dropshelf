package slug

import (
	"net/url"
	"strconv"
	"strings"
)

// Restored previews share the same wildcard certificate as ordinary previews.
// Pack the restore count and the seven-digit version in base 36 so even a
// 53-character slug has room for thousands of restores in a single DNS label.
// Every archive and restore increments the generation once.
const versionRange = 10_000_000

func previewPrefix(version int, generation int64) string {
	if generation == 0 {
		return "v" + strconv.Itoa(version)
	}
	if generation < 0 || generation%2 != 0 || generation/2 > (1<<63-1)/versionRange-1 || version < 1 || version >= versionRange {
		return ""
	}
	return "r" + strconv.FormatInt(generation/2*versionRange+int64(version), 36)
}

// RestoredVersion reads a restored preview label. The host checks the exact
// prefix against the current generation before serving files or platform calls.
func RestoredVersion(label string) int {
	if len(label) < 2 || len(label) > 14 || label[0] != 'r' || label[1] == '0' {
		return 0
	}
	n, err := strconv.ParseInt(label[1:], 36, 64)
	if err != nil || n < versionRange || strconv.FormatInt(n, 36) != label[1:] {
		return 0
	}
	return int(n % versionRange)
}

// PreviewMatches rejects an address issued before an archive and restore.
func PreviewMatches(host string, version int, generation int64) bool {
	prefix, _, found := strings.Cut(host, "--")
	want := previewPrefix(version, generation)
	return found && want != "" && strings.EqualFold(prefix, want)
}

// PreviewURL keeps the configured origin, port and slug. An old replica that
// cannot read the new label will reject it, never serve the published version.
func PreviewURL(address string, version int, generation int64) string {
	if generation == 0 || address == "" {
		return address
	}
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}
	_, suffix, found := strings.Cut(u.Host, "--")
	prefix := previewPrefix(version, generation)
	if !found || prefix == "" {
		return ""
	}
	u.Host = prefix + "--" + suffix
	label, _, _ := strings.Cut(u.Hostname(), ".")
	if len(label) > 63 {
		return ""
	}
	return u.String()
}

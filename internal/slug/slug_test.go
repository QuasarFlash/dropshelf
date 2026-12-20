package slug

import (
	"crypto/rand"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestSlugMaxLenReservesTheVersionBudget pins the limit to the arithmetic it comes from. A preview
// address is v<n>--<slug> in one DNS label: 8 for the version (v plus up to 7 digits), 2 for the
// separator, 53 for the slug, 63 in total. If this constant moves without the reservation moving
// with it, long-named drops silently lose their preview address, which is the defect the version
// number exists to remove.
func TestSlugMaxLenReservesTheVersionBudget(t *testing.T) {
	require.Equal(t, 53, MaxLen)
	require.Equal(t, 63, 8+2+MaxLen, "version budget + separator + slug is one DNS label")
	require.NoError(t, Validate(strings.Repeat("a", 53)))
	require.ErrorIs(t, Validate(strings.Repeat("a", 54)), ErrInvalid)
}

func TestValidate(t *testing.T) {
	for _, ok := range []string{"a", "a1", "brave-otter-42", "x-y", "abc123"} {
		require.NoError(t, Validate(ok), ok)
	}
	for _, bad := range []string{"", "-a", "a-", "A", "a_b", "a--b", "a.b", "_x", "xn--foo",
		"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"} {
		require.ErrorIs(t, Validate(bad), ErrInvalid, bad)
	}
}

func TestCheckerReserved(t *testing.T) {
	c := NewChecker([]string{"www", "Login"})
	require.ErrorIs(t, c.Check("www"), ErrReserved)
	require.ErrorIs(t, c.Check("login"), ErrReserved, "reserved list is case-insensitive")
	require.ErrorIs(t, c.Check("-bad"), ErrInvalid)
	require.NoError(t, c.Check("fine"))
	require.Equal(t, "reserved", c.Reason("www"))
	require.Equal(t, "invalid", c.Reason("-bad"))
	require.Equal(t, "", c.Reason("fine"))
}

// The word lists are the whole namespace the generator draws from, and any pair of them is shown
// to a user as a hostname, so both stay at 200 unique lowercase words.
func TestWordLists(t *testing.T) {
	word := regexp.MustCompile(`^[a-z]+$`)
	for name, list := range map[string][]string{"adjectives": adjectives, "nouns": nouns} {
		require.Len(t, list, 200, name)
		seen := map[string]bool{}
		for _, w := range list {
			require.Regexp(t, word, w, name)
			require.False(t, seen[w], "%s: %q appears twice", name, w)
			seen[w] = true
		}
	}
}

func TestGenerateShape(t *testing.T) {
	shape := regexp.MustCompile(`^[a-z]+-[a-z]+-\d{2}$`)
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		s := Generate(rand.Reader)
		require.Regexp(t, shape, s)
		require.NoError(t, Validate(s))
		seen[s] = true
	}
	require.Greater(t, len(seen), 150, "generator should not repeat often")
}

func TestRestoredPreview(t *testing.T) {
	name := strings.Repeat("a", 53)
	original := "http://v9999999--" + name + ".drop.localhost:50820"
	require.Equal(t, original, PreviewURL(original, 9999999, 0))
	for _, generation := range []int64{2, 4, 10000} {
		address := PreviewURL(original, 9999999, generation)
		prefix, rest, ok := strings.Cut(strings.TrimPrefix(address, "http://"), "--")
		require.True(t, ok)
		require.LessOrEqual(t, len(prefix), 8)
		require.Equal(t, name+".drop.localhost:50820", rest)
		require.Equal(t, 9999999, RestoredVersion(prefix))
		require.True(t, PreviewMatches(prefix+"--"+rest, 9999999, generation))
		require.False(t, PreviewMatches(prefix+"--"+rest, 9999999, generation-2))
	}
}

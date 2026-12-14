package config

import (
	"encoding"
	"errors"
	"reflect"
	"regexp"
	"strings"
	"sync"
)

// ProblemKind is what kind of error stopped a configuration from loading.
type ProblemKind string

const (
	ProblemValidation ProblemKind = "validation" // a *ValidationErrors: settings with wrong values
	ProblemUnsetEnv   ProblemKind = "unset-env"  // the file refers to environment variables that are not set
	ProblemRenamed    ProblemKind = "renamed"    // the file or the environment names a key that was renamed
	ProblemEnvValue   ProblemKind = "env-value"  // an environment variable holds a value its setting cannot take
	ProblemParse      ProblemKind = "parse"      // the file does not parse, or names a key there is none of
	ProblemRead       ProblemKind = "read"       // the file cannot be read
)

// problemError marks an error from Load or Parse with its kind, without changing its message.
type problemError struct {
	kind ProblemKind
	err  error
}

func (p *problemError) Error() string { return p.err.Error() }
func (p *problemError) Unwrap() error { return p.err }

func problem(k ProblemKind, err error) error {
	if err == nil {
		return nil
	}
	return &problemError{kind: k, err: err}
}

// KindOf says what kind of error err, from Load or Parse, is. An error it does not know is a parse
// error, the kind whose text is treated with the most care.
func KindOf(err error) ProblemKind {
	var ve *ValidationErrors
	if errors.As(err, &ve) {
		return ProblemValidation
	}
	var pe *problemError
	if errors.As(err, &pe) {
		return pe.kind
	}
	return ProblemParse
}

var (
	settingKey = regexp.MustCompile(`^[a-z][A-Za-z0-9]*(\.[A-Za-z0-9]+)*$`)
	keyIndex   = regexp.MustCompile(`\[[^\]]*\]`)
)

// keyOf is the setting a validation problem is about: its first word, without list positions. A
// problem names its setting first, and a test holds every message to that.
func keyOf(problem string) string {
	first, _, _ := strings.Cut(problem, " ")
	return keyIndex.ReplaceAllString(strings.TrimSuffix(first, ":"), "")
}

// ProblemKeys is the setting each validation problem is about, in order and without repeats, as
// "server.publicBaseURL". A problem's text can quote the value that is wrong, and its key cannot:
// anything that is not a key or a section of Config is given as "a setting", so no value can pass
// for a key however it is spelt. Nil when err holds no *ValidationErrors.
func ProblemKeys(err error) []string {
	var ve *ValidationErrors
	if !errors.As(err, &ve) {
		return nil
	}
	var keys []string
	for _, p := range ve.Problems {
		k := keyOf(p)
		if !settingKey.MatchString(k) || !knownKey(k) {
			k = "a setting"
		}
		if !containsString(keys, k) {
			keys = append(keys, k)
		}
	}
	return keys
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// knownKey reports whether key is a setting or a section of Config, as its YAML keys spell it. A
// list's items are reached without their position: auth.oauth.clients.idPrefix.
func knownKey(key string) bool {
	keysOnce.Do(func() {
		keys = map[string]bool{}
		walkKeys(reflect.TypeFor[Config](), "")
	})
	return keys[key]
}

var (
	keysOnce sync.Once
	keys     map[string]bool
)

func walkKeys(t reflect.Type, prefix string) {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || reflect.PointerTo(t).Implements(textUnmarshaler) {
		return
	}
	for i := range t.NumField() {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if name == "" || name == "-" {
			continue
		}
		key := name
		if prefix != "" {
			key = prefix + "." + name
		}
		keys[key] = true
		walkKeys(f.Type, key)
	}
}

var textUnmarshaler = reflect.TypeFor[encoding.TextUnmarshaler]()

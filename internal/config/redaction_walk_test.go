package config

import (
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// secretFields are the settings that hold a secret, by their path in the file. Redacted hides
// each of them; for the database URL it is the password inside it.
var secretFields = []string{
	"auth.oidc.clientSecret",
	"auth.session.secrets",
	"connectors.secrets",
	"storage.azure.connectionString",
	"database.url",
}

// notSecretFields are the settings whose names sound like a secret and are not one.
var notSecretFields = []string{
	"auth.oauth.accessTokenTTL", // how long a token lasts
}

// walkFields calls fn for every field of a struct type, with its path in the file, going into nested
// structs and the element type of a slice of structs.
func walkFields(t reflect.Type, prefix string, fn func(path string, f reflect.StructField)) {
	for i := range t.NumField() {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if name == "" || name == "-" {
			continue
		}
		path := prefix + name
		fn(path, f)
		ft := f.Type
		if ft.Kind() == reflect.Slice {
			ft = ft.Elem()
		}
		if ft.Kind() == reflect.Struct && ft.PkgPath() == t.PkgPath() {
			walkFields(ft, path+".", fn)
		}
	}
}

// fill sets every string and []string reachable from v to a marker naming its path.
func fill(v reflect.Value, prefix string) {
	t := v.Type()
	for i := range t.NumField() {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if name == "" || name == "-" {
			continue
		}
		path, fv := prefix+name, v.Field(i)
		switch {
		case fv.Kind() == reflect.String && f.Type == reflect.TypeOf(""):
			fv.SetString(marker(path))
		case fv.Kind() == reflect.Slice && f.Type.Elem() == reflect.TypeOf(""):
			fv.Set(reflect.ValueOf([]string{marker(path) + "-0", marker(path) + "-1"}))
		case fv.Kind() == reflect.Struct && f.Type.PkgPath() == t.PkgPath():
			fill(fv, path+".")
		case fv.Kind() == reflect.Slice && f.Type.Elem().Kind() == reflect.Struct:
			s := reflect.MakeSlice(f.Type, 1, 1)
			fill(s.Index(0), path+".")
			fv.Set(s)
		}
	}
}

func marker(path string) string { return "mark-" + strings.ReplaceAll(path, ".", "-") }

// strings collects every string reachable from v.
func allStrings(v reflect.Value, out *[]string) {
	switch v.Kind() {
	case reflect.String:
		*out = append(*out, v.String())
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				allStrings(v.Field(i), out)
			}
		}
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			allStrings(v.Index(i), out)
		}
	case reflect.Map:
		for _, k := range v.MapKeys() {
			allStrings(k, out)
			allStrings(v.MapIndex(k), out)
		}
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			allStrings(v.Elem(), out)
		}
	}
}

func TestRedactedHidesEverySecretField(t *testing.T) {
	var c Config
	fill(reflect.ValueOf(&c).Elem(), "")
	c.Database.URL = "postgres://u:" + marker("database.url") + "@h/db?sslpassword=" + marker("database.url") + "-q"
	var before []string
	allStrings(reflect.ValueOf(c), &before)
	for _, f := range secretFields {
		require.Contains(t, strings.Join(before, "\n"), marker(f), "the walk did not fill %s", f)
	}
	var got []string
	allStrings(reflect.ValueOf(c.Redacted()).Elem(), &got)
	all := strings.Join(got, "\n")
	for _, f := range secretFields {
		require.NotContains(t, all, marker(f), "%s is a secret and Redacted shows it", f)
	}
	require.Contains(t, all, marker("server.baseDomain"), "the walk reached the rest")
}

func TestNoUnlistedSecretField(t *testing.T) {
	walkFields(reflect.TypeOf(Config{}), "", func(path string, f reflect.StructField) {
		if f.Type.Kind() == reflect.Struct || (f.Type.Kind() == reflect.Slice && f.Type.Elem().Kind() == reflect.Struct) {
			return
		}
		for _, w := range []string{"Secret", "Password", "Token", "Key", "Credential", "Connection"} {
			if strings.Contains(f.Name, w) && !listed(secretFields, path) && !listed(notSecretFields, path) {
				t.Errorf("%s (%s) sounds like a secret: add it to Redacted and secretFields, or to notSecretFields", path, f.Name)
				return
			}
		}
	})
}

func listed(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// Package i18n holds every interface string, in Spanish and English.
//
// Templates never contain text; they call T with a key. A key missing in one
// language falls back to the other, and Missing lists such keys for the
// style guide page. The user's own data (account names, payees) is never
// translated.
package i18n

import (
	"embed"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

//go:embed locales/*.json
var files embed.FS

// Langs lists the supported languages; the first is the default.
var Langs = []string{"es", "en"}

var catalogs = map[string]map[string]string{}

func init() {
	for _, lang := range Langs {
		b, err := files.ReadFile("locales/" + lang + ".json")
		if err != nil {
			panic(err)
		}
		m := map[string]string{}
		if err := json.Unmarshal(b, &m); err != nil {
			panic(fmt.Sprintf("i18n: %s.json: %v", lang, err))
		}
		catalogs[lang] = m
	}
}

// Valid reports whether lang is supported.
func Valid(lang string) bool {
	_, ok := catalogs[lang]
	return ok
}

// Localizer translates keys into one language.
type Localizer struct{ Lang string }

// For returns a Localizer for lang, or for the default language.
func For(lang string) Localizer {
	if !Valid(lang) {
		lang = Langs[0]
	}
	return Localizer{Lang: lang}
}

// T returns the text for key, formatted with args when given. A key missing
// in this language uses the other one; a key missing everywhere shows as
// itself so it is easy to spot.
func (l Localizer) T(key string, args ...any) string {
	s, ok := catalogs[l.Lang][key]
	if !ok {
		for _, other := range Langs {
			if s, ok = catalogs[other][key]; ok {
				break
			}
		}
	}
	if !ok {
		return key
	}
	if len(args) > 0 {
		return fmt.Sprintf(s, args...)
	}
	return s
}

// Is reports whether this is the given language (for templates).
func (l Localizer) Is(lang string) bool { return l.Lang == lang }

// FromAcceptLanguage picks the first supported language in an
// Accept-Language header, or the default.
func FromAcceptLanguage(header string) string {
	for _, part := range strings.Split(header, ",") {
		tag := strings.ToLower(strings.TrimSpace(strings.SplitN(part, ";", 2)[0]))
		if i := strings.IndexAny(tag, "-_"); i > 0 {
			tag = tag[:i]
		}
		if Valid(tag) {
			return tag
		}
	}
	return Langs[0]
}

// MissingKey is a key that one language lacks.
type MissingKey struct{ Key, Lang string }

// Missing lists keys present in one language but not the other.
func Missing() []MissingKey {
	var out []MissingKey
	for _, a := range Langs {
		for _, b := range Langs {
			if a == b {
				continue
			}
			for k := range catalogs[a] {
				if _, ok := catalogs[b][k]; !ok {
					out = append(out, MissingKey{Key: k, Lang: b})
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

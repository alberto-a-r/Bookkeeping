package i18n

import "testing"

func TestCatalogsMatch(t *testing.T) {
	for _, m := range Missing() {
		t.Errorf("key %q is missing in %s", m.Key, m.Lang)
	}
}

func TestT(t *testing.T) {
	if got := For("en").T("login.title"); got != "Sign in" {
		t.Errorf("en login.title = %q", got)
	}
	if got := For("es").T("settings.codes.value", 9); got != "9 de 10" {
		t.Errorf("es format = %q", got)
	}
	if got := For("xx").Lang; got != "es" {
		t.Errorf("unknown language falls back to %q, want es", got)
	}
	if got := For("en").T("no.such.key"); got != "no.such.key" {
		t.Errorf("unknown key = %q", got)
	}
}

func TestFromAcceptLanguage(t *testing.T) {
	cases := map[string]string{
		"en-US,en;q=0.9,es;q=0.8": "en",
		"es-CL,es;q=0.9":          "es",
		"fr-FR,en;q=0.5":          "en",
		"de":                      "es",
		"":                        "es",
	}
	for h, want := range cases {
		if got := FromAcceptLanguage(h); got != want {
			t.Errorf("FromAcceptLanguage(%q) = %q, want %q", h, got, want)
		}
	}
}

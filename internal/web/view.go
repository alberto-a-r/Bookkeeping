package web

import (
	"html/template"
	"net/http"
	"strings"
	"time"

	"finance/internal/i18n"
	"finance/internal/money"
)

const langCookie = "lang"

// loc picks the request's language: the saved choice, else the browser's.
func (s *Server) loc(r *http.Request) i18n.Localizer {
	if c, err := r.Cookie(langCookie); err == nil && i18n.Valid(c.Value) {
		return i18n.For(c.Value)
	}
	return i18n.For(i18n.FromAcceptLanguage(r.Header.Get("Accept-Language")))
}

// setLang saves the language choice and returns to the page it came from.
func (s *Server) setLang(w http.ResponseWriter, r *http.Request) {
	if lang := r.PostFormValue("lang"); i18n.Valid(lang) {
		http.SetCookie(w, &http.Cookie{
			Name: langCookie, Value: lang, Path: "/", MaxAge: int((365 * 24 * time.Hour) / time.Second),
			HttpOnly: true, Secure: s.cfg.CookieSecure, SameSite: http.SameSiteLaxMode,
		})
	}
	http.Redirect(w, r, localPath(r.PostFormValue("next")), http.StatusSeeOther)
}

// localPath keeps redirects on this site: only plain absolute paths pass.
func localPath(p string) string {
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.ContainsAny(p, "\\\r\n") {
		return "/"
	}
	return p
}

type navItem struct {
	Key, Href, Icon string
	Current         bool
}

// navItems lists only destinations that exist; later phases add theirs.
func navItems(path string) []navItem {
	items := []navItem{
		{Key: "nav.home", Href: "/", Icon: "home"},
		{Key: "nav.transactions", Href: "/transactions", Icon: "list"},
		{Key: "nav.accounts", Href: "/accounts", Icon: "wallet"},
		{Key: "nav.settings", Href: "/settings", Icon: "settings"},
	}
	for i := range items {
		items[i].Current = items[i].Href == path || (items[i].Href != "/" && strings.HasPrefix(path, items[i].Href+"/"))
	}
	return items
}

var symbols = map[string]string{"CLP": "$", "USD": "US$", "EUR": "€", "UF": "UF"}

// amountHTML is the signature amount treatment used everywhere: the currency
// symbol small, raised and muted; the integer part at full weight; decimals
// smaller. plus marks income: a leading + and the income color.
func amountHTML(code string, minor int64, decimals int, plus bool) template.HTML {
	sym, ok := symbols[code]
	if !ok {
		sym = template.HTMLEscapeString(code) + " "
	}
	sign := ""
	switch {
	case minor < 0:
		sign = "−"
		minor = -minor
	case plus && minor > 0:
		sign = "+"
	}
	whole, dec, _ := strings.Cut(money.Format(minor, decimals), ",")
	class := "amt"
	if plus && sign == "+" {
		class += " amt-income"
	}
	var b strings.Builder
	b.WriteString(`<span class="` + class + `"><span class="amt-sym">` + sign + sym + `</span>` + whole)
	if dec != "" {
		b.WriteString(`<span class="amt-dec">,` + dec + `</span>`)
	}
	b.WriteString(`</span>`)
	return template.HTML(b.String())
}

// plainAmount is an amount as plain text, for secondary lines: "US$24,99".
func plainAmount(code string, minor int64, decimals int) string {
	sym, ok := symbols[code]
	if !ok {
		sym = code + " "
	}
	sign := ""
	if minor < 0 {
		sign, minor = "−", -minor
	}
	return sign + sym + money.Format(minor, decimals)
}

// icons is the one outline set (Lucide-style: 24px grid, 1.75 stroke).
var icons = map[string]string{
	"eye":        `<path d="M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7S2 12 2 12z"/><circle cx="12" cy="12" r="3"/>`,
	"eye-off":    `<path d="M9.9 4.24A9.1 9.1 0 0 1 12 4c6.5 0 10 7 10 7a17.6 17.6 0 0 1-2.16 3.19"/><path d="M14.12 14.12a3 3 0 1 1-4.24-4.24"/><path d="M17.94 17.94A10.1 10.1 0 0 1 12 20c-6.5 0-10-7-10-7a17.9 17.9 0 0 1 5.06-5.94"/><path d="m2 2 20 20"/>`,
	"upload":     `<path d="M12 21V9"/><path d="m7 14 5-5 5 5"/><path d="M4 3h16"/>`,
	"list":       `<path d="M8 6h13M8 12h13M8 18h13M3 6h.01M3 12h.01M3 18h.01"/>`,
	"plus":       `<path d="M12 5v14M5 12h14"/>`,
	"arrow-up":   `<path d="M7 17 17 7"/><path d="M8 7h9v9"/>`,
	"arrow-down": `<path d="M17 7 7 17"/><path d="M16 17H7V8"/>`,
	"swap":       `<path d="m17 3 4 4-4 4"/><path d="M3 7h18"/><path d="m7 21-4-4 4-4"/><path d="M21 17H3"/>`,
	"left":       `<path d="m15 18-6-6 6-6"/>`,
	"search":     `<circle cx="11" cy="11" r="7"/><path d="m20 20-3.5-3.5"/>`,
	"download":   `<path d="M12 3v12"/><path d="m7 10 5 5 5-5"/><path d="M4 21h16"/>`,
	"trash":      `<path d="M4 7h16M10 11v6M14 11v6"/><path d="M6 7l1 13h10l1-13"/><path d="M9 7V4h6v3"/>`,
	"home":       `<path d="M3 10.5 12 3l9 7.5"/><path d="M5 9.5V21h14V9.5"/>`,
	"settings":   `<path d="M4 6h9M17 6h3M4 12h3M11 12h9M4 18h11M19 18h1"/><circle cx="15" cy="6" r="2"/><circle cx="9" cy="12" r="2"/><circle cx="17" cy="18" r="2"/>`,
	"logout":     `<path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4"/><path d="m16 17 5-5-5-5"/><path d="M21 12H9"/>`,
	"check":      `<path d="M20 6 9 17l-5-5"/>`,
	"x":          `<path d="M6 6l12 12M18 6 6 18"/>`,
	"alert":      `<circle cx="12" cy="12" r="9"/><path d="M12 8v5M12 16.5v.01"/>`,
	"chevron":    `<path d="m9 18 6-6-6-6"/>`,
	"bank":       `<path d="M3 21h18M5 21V10M19 21V10M9.5 21V10M14.5 21V10M3 10l9-6 9 6z"/>`,
	"cash":       `<rect x="2" y="6" width="20" height="12" rx="2"/><circle cx="12" cy="12" r="2.5"/><path d="M6 12h.01M18 12h.01"/>`,
	"card":       `<rect x="2" y="5" width="20" height="14" rx="2"/><path d="M2 10h20M6 15h4"/>`,
	"trend":      `<path d="m3 17 6-6 4 4 8-8"/><path d="M15 7h6v6"/>`,
	"wallet":     `<path d="M20 7H5a2 2 0 0 1 0-4h13v4"/><path d="M3 5v13a2 2 0 0 0 2 2h15V7"/><path d="M16 13.5h.01"/>`,
	"cart":       `<circle cx="9" cy="20" r="1.5"/><circle cx="18" cy="20" r="1.5"/><path d="M2 3h3l2.4 11.2a2 2 0 0 0 2 1.6h8.2a2 2 0 0 0 2-1.5L21 8H6"/>`,
	"more":       `<circle cx="5" cy="12" r="1.5" fill="currentColor" stroke="none"></circle><circle cx="12" cy="12" r="1.5" fill="currentColor" stroke="none"></circle><circle cx="19" cy="12" r="1.5" fill="currentColor" stroke="none"></circle>`, "users": `<circle cx="9" cy="8" r="3.5"></circle><path d="M2.5 20a6.5 6.5 0 0 1 13 0"></path><path d="M16 4.6a3.5 3.5 0 0 1 0 6.8M18.5 14.2A6.5 6.5 0 0 1 21.5 20"></path>`,
	"inbox": `<path d="M22 12h-6l-2 3h-4l-2-3H2"/><path d="M5.5 5h13L22 12v6a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2v-6z"/>`,
}

func iconHTML(name string) template.HTML {
	return template.HTML(`<svg class="icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" ` +
		`stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">` + icons[name] + `</svg>`)
}

var kindIcons = map[string]string{
	"checking": "bank", "savings": "bank", "cash": "cash", "credit_card": "card", "fund": "trend", "deposit": "trend",
}

func kindIcon(kind string) string {
	if i, ok := kindIcons[kind]; ok {
		return i
	}
	return "wallet"
}

// pairOf lets a template pass two values to a sub-template.
type pairOf struct{ A, B any }

var templateFuncs = template.FuncMap{
	"pair": func(a, b any) pairOf { return pairOf{a, b} },
	"list": func(items ...string) []string { return items },
	"icon": iconHTML,
	"amount": func(code string, minor int64, decimals int) template.HTML {
		return amountHTML(code, minor, decimals, false)
	},
	"amountPlus": func(code string, minor int64, decimals int) template.HTML {
		return amountHTML(code, minor, decimals, true)
	},
}

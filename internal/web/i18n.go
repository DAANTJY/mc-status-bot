package web

import (
	"html/template"
	"net/http"
	"strings"
	"time"

	"mc-status-bot/internal/status"
)

// lang is a dashboard language. English is the source language; Dutch is a translation table.
type lang string

const (
	langEN lang = "en"
	langNL lang = "nl"

	langCookie = "mcsb_lang"
)

var langs = []lang{langEN, langNL}

// dutch maps the English UI text to Dutch. Missing entries fall back to English.
var dutch = map[string]string{
	"Overview of your Minecraft servers": "Overzicht van je Minecraft servers",
	"checked every":                      "controle elke",
	"Language":                           "Taal",
	"Period":                             "Periode",
	"1h":                                 "1u",
	"24h":                                "24u",
	"Statistics":                         "Statistieken",
	"Activity & logs":                    "Activiteit & logs",
	"Availability and samples, calculated from stored checks.": "Beschikbaarheid en metingen, berekend uit opgeslagen controles.",
	"Status changes, version changes and monitor errors.":      "Statuswijzigingen, versiewijzigingen en monitorfouten.",
	"Bot online":          "Bot online",
	"Bot offline":         "Bot offline",
	"for":                 "sinds",
	"Started":             "Gestart",
	"Players online":      "Spelers online",
	"servers online":      "servers online",
	"Response time":       "Reactietijd",
	"Availability":        "Beschikbaarheid",
	"last 24h":            "laatste 24u",
	"last 7 days":         "laatste 7 dagen",
	"Player activity":     "Spelersactiviteit",
	"Loading chart…":      "Grafiek laden…",
	"Performance":         "Prestaties",
	"Occupancy":           "Bezetting",
	"of":                  "van",
	"slots":               "plekken",
	"online for":          "online sinds",
	"Server details":      "Serverdetails",
	"Address":             "Adres",
	"Copy address":        "Kopieer adres",
	"Version":             "Versie",
	"Checked":             "Gecontroleerd",
	"not yet":             "nog geen",
	"Error":               "Fout",
	"Transitions":         "Overgangen",
	"Avg. latency":        "Gem. latency",
	"Longest uptime":      "Langste uptime",
	"Samples":             "Metingen",
	"Uptime history":      "Uptime-geschiedenis",
	"Online":              "Online",
	"Partial":             "Deels",
	"Offline":             "Offline",
	"No data":             "Geen data",
	"Recent activity":     "Recente activiteit",
	"No events yet.":      "Nog geen gebeurtenissen.",
	"Recent errors":       "Recente fouten",
	"No errors recorded.": "Geen fouten geregistreerd.",
	"Memory":              "Geheugen",
	"connected":           "verbonden",
	"not connected":       "niet verbonden",
	"unknown":             "onbekend",
	"Player names are a sample from the status ping; Bedrock provides no names.":            "Spelersnamen zijn een steekproef uit de status-ping; Bedrock levert geen namen.",
	"Read-only dashboard: nothing on this page can change the bot or the servers.":          "Alleen-lezen dashboard: niets op deze pagina kan de bot of de servers aanpassen.",
	"Availability and uptime are estimates from polling samples, not exact process uptime.": "Beschikbaarheid en uptime zijn schattingen op basis van polling-metingen, geen exacte proces-uptime.",
	"Insufficient data":                  "Onvoldoende gegevens",
	"Stale":                              "Verouderd",
	"Unknown":                            "Onbekend",
	"Version changed":                    "Versie gewijzigd",
	"Player threshold":                   "Spelersdrempel",
	"Dashboard temporarily unavailable.": "Dashboard tijdelijk niet beschikbaar.",
}

var dutchErrors = map[status.ErrorCategory]string{
	status.ErrTimeout:  "time-out (geen antwoord)",
	status.ErrRefused:  "verbinding geweigerd",
	status.ErrDNS:      "DNS-fout (hostnaam niet gevonden)",
	status.ErrNetwork:  "netwerkfout",
	status.ErrProtocol: "onverwacht antwoord van server",
	status.ErrInternal: "interne fout",
}

func (l lang) t(s string) string {
	if l == langNL {
		if v, ok := dutch[s]; ok {
			return v
		}
	}
	return s
}

// errText describes an error category in the page language; it never shows technical details.
func (l lang) errText(c status.ErrorCategory) string {
	if l == langNL {
		if v, ok := dutchErrors[c]; ok {
			return v
		}
	}
	return c.Describe()
}

// pickLang chooses the language: an explicit ?lang= (remembered in a cookie), then the cookie,
// then English. Unknown values are ignored, so the parameter can never inject anything.
func pickLang(w http.ResponseWriter, r *http.Request, basePath string) lang {
	if q := lang(strings.ToLower(r.URL.Query().Get("lang"))); q == langNL || q == langEN {
		http.SetCookie(w, &http.Cookie{Name: langCookie, Value: string(q), Path: basePath, MaxAge: 365 * 24 * 3600,
			HttpOnly: true, Secure: r.TLS != nil, SameSite: http.SameSiteLaxMode})
		return q
	}
	if c, err := r.Cookie(langCookie); err == nil && (lang(c.Value) == langNL || lang(c.Value) == langEN) {
		return lang(c.Value)
	}
	return langEN
}

// funcsFor returns the template functions with the language-dependent ones bound to l.
func funcsFor(l lang) template.FuncMap {
	f := template.FuncMap{}
	for k, v := range funcs {
		f[k] = v
	}
	// Durations are rendered as "1d 2h 3m"; Dutch writes hours as "u".
	hours := func(s string) string {
		if l == langNL {
			return strings.ReplaceAll(s, "h ", "u ")
		}
		return s
	}
	f["t"] = l.t
	f["errText"] = func(c any) string {
		switch v := c.(type) {
		case status.ErrorCategory:
			return l.errText(v)
		case string:
			return l.errText(status.ErrorCategory(v))
		}
		return ""
	}
	f["pct"] = func(p *float64) string {
		if p == nil {
			return l.t("Insufficient data")
		}
		return funcs["pct"].(func(*float64) string)(p)
	}
	f["dur"] = func(sec any) string {
		if v, ok := sec.(*int64); ok && v == nil {
			return l.t("Insufficient data")
		}
		return hours(funcs["dur"].(func(any) string)(sec))
	}
	f["since"] = func(t *time.Time) string { return hours(funcs["since"].(func(*time.Time) string)(t)) }
	f["availLabel"] = func(a string) string { return l.t(funcs["availLabel"].(func(string) string)(a)) }
	f["eventLabel"] = func(k status.EventKind) string {
		return l.t(funcs["eventLabel"].(func(status.EventKind) string)(k))
	}
	return f
}

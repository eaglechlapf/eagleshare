package main

import (
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The English texts in the code and the templates are the keys. Another
// language is a file web/i18n/<language>.json that maps them. The JSON API
// always answers in English and the scripts translate, see static/i18n.js.
var languages = []string{"en", "de"} // the first one is the fallback

var languageNames = map[string]string{"en": "English", "de": "Deutsch"}

const (
	languageCookie   = "eagleshare_language"
	languageLifetime = 365 * 24 * time.Hour
)

// language is the one chosen on the page, or else the supported language the
// browser likes best.
func language(r *http.Request) string {
	if c, err := r.Cookie(languageCookie); err == nil && slices.Contains(languages, c.Value) {
		return c.Value
	}
	best, bestQuality := languages[0], 0.0
	for _, part := range strings.Split(strings.Join(r.Header.Values("Accept-Language"), ","), ",") {
		tag, params, _ := strings.Cut(part, ";")
		quality := 1.0
		if q, ok := strings.CutPrefix(strings.TrimSpace(params), "q="); ok {
			var err error
			if quality, err = strconv.ParseFloat(q, 64); err != nil {
				continue
			}
		}
		primary, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(tag)), "-")
		for _, l := range languages {
			if primary == l && quality > bestQuality {
				best, bestQuality = l, quality
			}
		}
	}
	return best
}

// switchLanguage handles the links of the language switch: it remembers the
// choice and leads back to the same page. It works without JavaScript.
func (a *app) switchLanguage(w http.ResponseWriter, r *http.Request) bool {
	query := r.URL.Query()
	lang := query.Get("lang")
	if r.Method != http.MethodGet || !slices.Contains(languages, lang) {
		return false
	}
	a.setCookie(w, r, languageCookie, lang, "/", http.SameSiteLaxMode, languageLifetime)
	query.Del("lang")
	// Exactly one slash in front, so that this can never lead to another site.
	target := url.URL{Path: "/" + strings.TrimLeft(r.URL.Path, `/\`), RawQuery: query.Encode()}
	http.Redirect(w, r, target.String(), http.StatusSeeOther)
	return true
}

type languageLink struct{ Code, Name string }

func otherLanguages(current string) []languageLink {
	var links []languageLink
	for _, l := range languages {
		if l != current {
			links = append(links, languageLink{l, languageNames[l]})
		}
	}
	return links
}

func loadMessages(lang string) (map[string]string, error) {
	messages := map[string]string{}
	if lang == languages[0] {
		return messages, nil
	}
	b, err := webFS.ReadFile("web/i18n/" + lang + ".json")
	if err != nil {
		return nil, err
	}
	return messages, json.Unmarshal(b, &messages)
}

// parseTemplates prepares the pages once per language.
func parseTemplates(assetVersion string) (map[string]*template.Template, error) {
	all := map[string]*template.Template{}
	for _, lang := range languages {
		messages, err := loadMessages(lang)
		if err != nil {
			return nil, err
		}
		// t translates a text and fills in {name} from pairs of name and value.
		t := func(text string, values ...string) string {
			if translated := messages[text]; translated != "" {
				text = translated
			}
			pairs := make([]string, len(values))
			for i := range values {
				pairs[i] = values[i]
				if i%2 == 0 {
					pairs[i] = "{" + values[i] + "}"
				}
			}
			return strings.NewReplacer(pairs...).Replace(text)
		}
		tpl, err := template.New("").Funcs(template.FuncMap{
			"t": t,
			"count": func(n int, one, many string) string {
				if n == 1 {
					many = one
				}
				return t(many, "n", strconv.Itoa(n))
			},
			"otherLanguages": func() []languageLink { return otherLanguages(lang) },
			"upper":          strings.ToUpper,
			"lang":           func() string { return lang },
			"messages":       func() map[string]string { return messages },
			"asset":          func(name string) string { return "/static/" + assetVersion + "/" + name },
			"size":           func(n int64) string { return formatSize(n, lang) },
			"date":           func(t *time.Time) string { return formatDate(*t, lang) },
		}).ParseFS(webFS, "web/templates/*.html")
		if err != nil {
			return nil, err
		}
		all[lang] = tpl
	}
	return all, nil
}

func formatSize(n int64, lang string) string {
	units := []string{"B", "KB", "MB", "GB", "TB"}
	v, i := float64(n), 0
	for v >= 1000 && i < len(units)-1 {
		v /= 1000
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d\u00a0B", n)
	}
	s := fmt.Sprintf("%.1f\u00a0%s", v, units[i])
	if lang == "de" {
		s = strings.Replace(s, ".", ",", 1)
	}
	return s
}

func formatDate(t time.Time, lang string) string {
	if lang == "de" {
		return t.Local().Format("02.01.2006, 15:04 Uhr")
	}
	return t.Local().Format("2 Jan 2006, 15:04")
}

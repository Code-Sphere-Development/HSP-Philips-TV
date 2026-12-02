package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const pageJS = "philipstv-page.js"

func readTexts(t *testing.T) map[string]map[string]string {
	t.Helper()
	texts := map[string]map[string]string{}
	for _, lang := range []string{"de", "en"} {
		b, err := os.ReadFile(filepath.Join("plugin", "i18n", lang+".json"))
		if err != nil {
			t.Fatal(err)
		}
		tx := map[string]string{}
		if err := json.Unmarshal(b, &tx); err != nil {
			t.Fatal(err)
		}
		texts[lang] = tx
	}
	return texts
}

func readPage(t *testing.T) string {
	b, err := os.ReadFile(filepath.Join("plugin", "ui", pageJS))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestManifest(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("plugin", "plugin.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	m := string(raw)
	got := map[string]string{}
	for _, line := range strings.Split(m, "\n") {
		line, _, _ = strings.Cut(line, "#")
		k, v, ok := strings.Cut(line, ":")
		if ok && !strings.HasPrefix(k, " ") {
			got[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	for k, v := range map[string]string{"id": "philipstv", "name": "{de: Philips TV, en: Philips TV}", "protocol": "1",
		"executable": "plugin-philipstv", "config_schema": "schema.json", "translations": "i18n"} {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	if !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(got["version"]) {
		t.Errorf("version %q", got["version"])
	}
	for _, want := range []string{"element: philipstv-page", "element: philipstv-add-page", "script: ui/" + pageJS, "add_device:", "page: add"} {
		if !strings.Contains(m, want) {
			t.Errorf("manifest lacks %q", want)
		}
	}
	if n := strings.Count(m, "min: admin"); n != 7 { // 2 pages + 5 actions
		t.Errorf("%d admin-only entries, want 7", n)
	}
	for _, bad := range []string{"min: control", "min: view", "needs:", "provides:", "builtin"} {
		if strings.Contains(m, bad) {
			t.Errorf("manifest has %q", bad)
		}
	}
	for _, a := range []string{"list", "discover", "pair_start", "pair_confirm", "remove"} {
		if !strings.Contains(m, "{id: "+a+", min: admin}") {
			t.Errorf("action %s missing", a)
		}
	}
}

func TestSchema(t *testing.T) {
	raw, _ := os.ReadFile(filepath.Join("plugin", "schema.json"))
	var s struct {
		Type       string `json:"type"`
		Properties map[string]struct {
			Type    string  `json:"type"`
			Title   string  `json:"title"`
			Default float64 `json:"default"`
			Min     int     `json:"minimum"`
			Max     int     `json:"maximum"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	p := s.Properties["poll_seconds"]
	if s.Type != "object" || len(s.Properties) != 1 || p.Type != "integer" || p.Min != minPollSeconds || p.Max != maxPollSeconds || int(p.Default) != defaultPollSeconds {
		t.Errorf("%+v", s)
	}
	for lang, tx := range readTexts(t) {
		if tx[p.Title] == "" {
			t.Errorf("%s: no text for %s", lang, p.Title)
		}
	}
}

func TestTextsCompleteBothWays(t *testing.T) {
	texts := readTexts(t)
	for k, v := range texts["de"] {
		if v == "" || texts["en"][k] == "" {
			t.Errorf("key %s: de %q, en %q", k, v, texts["en"][k])
		}
	}
	for k := range texts["en"] {
		if texts["de"][k] == "" {
			t.Errorf("key %s missing in de", k)
		}
	}
}

var keyRe = regexp.MustCompile(`'(philipstv\.(?:ui|add|val)\.[a-z_.]+)'`)

// Every text key the page uses exists in both languages; no stale keys.
func TestPageTextKeysBothWays(t *testing.T) {
	js := readPage(t)
	used := map[string]bool{}
	for _, m := range keyRe.FindAllStringSubmatch(js, -1) {
		used[m[1]] = true
	}
	if len(used) < 25 {
		t.Fatalf("found only %d keys", len(used))
	}
	for lang, tx := range readTexts(t) {
		for k := range used {
			if tx[k] == "" {
				t.Errorf("%s: no text for %s", lang, k)
			}
		}
		for k := range tx {
			dynamic := strings.HasPrefix(k, "philipstv.err.") || strings.HasPrefix(k, "philipstv.status.") || strings.HasPrefix(k, "philipstv.config.")
			if !used[k] && !dynamic {
				t.Errorf("%s: key %s is not used by the page", lang, k)
			}
		}
		for _, s := range []string{"on", "standby", "offline", "unknown"} {
			if tx["philipstv.status."+s] == "" {
				t.Errorf("%s: status %s", lang, s)
			}
		}
	}
	// Every error code the plugin returns has a text.
	codes := map[string]bool{}
	for _, f := range []string{"actions.go", "pair.go"} {
		b, _ := os.ReadFile(f)
		for _, m := range regexp.MustCompile(`pluginsdk\.Errorf\("([a-z_]+)"`).FindAllStringSubmatch(string(b), -1) {
			codes[m[1]] = true
		}
	}
	delete(codes, "unknown_action")
	for lang, tx := range readTexts(t) {
		for c := range codes {
			if tx["philipstv.err."+c] == "" {
				t.Errorf("%s: no text for error %s", lang, c)
			}
		}
	}
}

// The page runs in a sandboxed iframe (allow-scripts only, opaque origin).
func TestPageWorksInSandbox(t *testing.T) {
	js := readPage(t)
	for _, bad := range []string{"createElement('form'", "el('form'", "addEventListener('submit'", "window.top", "window.parent", "parent.", "XMLHttpRequest", "localStorage", "document.cookie", "innerHTML"} {
		if strings.Contains(js, bad) {
			t.Errorf("page uses %q, which does not work in the sandbox", bad)
		}
	}
	if n := strings.Count(js, "fetch("); n != 1 || !strings.Contains(js, "window.origin === 'null'") {
		t.Errorf("%d fetch calls, the only one must be the guarded text fallback", n)
	}
	if !strings.Contains(js, "window.smarthome.t") || strings.Index(js, "window.smarthome.t") > strings.Index(js, "texts[key]") {
		t.Error("window.smarthome.t must be asked before the fallback texts")
	}
	if !strings.Contains(js, "type: 'button'") || !strings.Contains(js, "ev.key === 'Enter'") {
		t.Error("buttons must be type=button and Enter handled by hand")
	}
	for _, call := range regexp.MustCompile(`call\('(\w+)'`).FindAllStringSubmatch(js, -1) {
		switch call[1] {
		case "list", "discover", "pair_start", "pair_confirm", "remove":
		default:
			t.Errorf("page calls action %q", call[1])
		}
	}
	if !strings.Contains(js, "window.smarthome.pluginAction(PLUGIN_ID") {
		t.Error("actions must go through pluginAction")
	}
}

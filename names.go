package main

import "strings"

// defaultLocale is used when the core sends no or an unknown language.
const defaultLocale = "de"

// normalizeLocale reduces the system language sent by the core ("de", "en",
// perhaps "de-DE") to a supported one; anything else becomes "de".
func normalizeLocale(locale string) string {
	l := strings.ToLower(strings.TrimSpace(locale))
	if i := strings.IndexAny(l, "-_"); i > 0 {
		l = l[:i]
	}
	if l == "de" || l == "en" {
		return l
	}
	return defaultLocale
}

// capNames are the names of capabilities and availability reasons by key:
// {de, en}.
var capNames = map[string][2]string{
	"player":          {"Fernseher", "TV"},
	"mute":            {"Stumm", "Mute"},
	"source":          {"Quelle", "Source"},
	"channel":         {"Sender", "Channel"},
	"app":             {"App", "App"},
	"nowplaying":      {"Läuft gerade", "Now playing"},
	"ambilight":       {"Ambilight", "Ambilight"},
	"ambilight_style": {"Ambilight-Stil", "Ambilight style"},
	"online":          {"Erreichbar", "Reachable"},
	"model":           {"Modell", "Model"},
	"software":        {"Softwareversion", "Software version"},
	"api":             {"API-Version", "API version"},

	"key_home":       {"Home", "Home"},
	"key_back":       {"Zurück", "Back"},
	"key_confirm":    {"OK", "OK"},
	"key_up":         {"Hoch", "Up"},
	"key_down":       {"Runter", "Down"},
	"key_left":       {"Links", "Left"},
	"key_right":      {"Rechts", "Right"},
	"key_options":    {"Optionen", "Options"},
	"key_info":       {"Info", "Info"},
	"key_source":     {"Quellenmenü", "Source menu"},
	"key_channel_up": {"Sender +", "Channel +"},
	"key_channel_dn": {"Sender −", "Channel −"},

	"reason_unauthorized": {"Kopplung abgelehnt – Fernseher neu koppeln", "Pairing rejected – pair the TV again"},
	"reason_cert":         {"Zertifikat des Fernsehers hat sich geändert – neu koppeln", "The TV's certificate changed – pair it again"},
}

// text returns the name with the given key in the locale (normalized here);
// an unknown key returns itself.
func text(locale, key string) string {
	n, ok := capNames[key]
	if !ok {
		return key
	}
	if normalizeLocale(locale) == "en" {
		return n[1]
	}
	return n[0]
}

// styleLabels are German texts of known Ambilight styles and settings; other
// values are shown as readable English words.
var styleLabels = map[string]string{
	"FOLLOW_VIDEO": "Video folgen", "FOLLOW_AUDIO": "Audio folgen", "FOLLOW_COLOR": "Farbe folgen", "FOLLOW_APP": "App folgen",
	"STANDARD": "Standard", "NATURAL": "Natürlich", "IMMERSIVE": "Mitreißend", "VIVID": "Lebhaft", "GAME": "Spiel",
	"COMFORT": "Komfort", "RELAX": "Entspannt", "LOUNGE": "Lounge",
}

func prettyWord(id string) string {
	w := strings.ToLower(strings.ReplaceAll(id, "_", " "))
	if w == "" {
		return id
	}
	return strings.ToUpper(w[:1]) + w[1:]
}

// styleLabel is the text of an Ambilight option "STYLE" or "STYLE/SETTING".
func styleLabel(locale, id string) string {
	parts := strings.Split(id, "/")
	for i, p := range parts {
		if normalizeLocale(locale) == "de" {
			if l, ok := styleLabels[strings.ToUpper(p)]; ok {
				parts[i] = l
				continue
			}
		}
		parts[i] = prettyWord(p)
	}
	return strings.Join(parts, " – ")
}

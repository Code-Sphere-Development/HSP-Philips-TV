package main

import (
	"context"
	"encoding/json"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	maxOptions = 1000
	listsEvery = 10 * time.Minute

	playTVPackage = "org.droidtv.playtv" // the TV app of Android TVs
)

type option struct{ ID, Label string }

type appEntry struct {
	ID, Label string
	Intent    json.RawMessage // sent back unchanged to launch the app
}

// lists are the things the TV offers to choose from, read now and then.
type lists struct {
	fetched       time.Time
	sources       []option // old API only
	channels      []option
	channelListID string
	apps          []appEntry
	styles        []option // ID "STYLE" or "STYLE/SETTING"
	ambilight     bool
	hasApps       bool
}

func sortOptionsByLabel(o []option) {
	sort.SliceStable(o, func(i, j int) bool {
		a, b := strings.ToLower(o[i].Label), strings.ToLower(o[j].Label)
		if a != b {
			return a < b
		}
		return o[i].ID < o[j].ID
	})
}

// fetchLists reads sources, channels, apps and Ambilight styles; what the TV
// does not know stays empty. Only errors that say the TV is gone or refuses us
// are returned.
func fetchLists(ctx context.Context, c *conn, ver int) (lists, error) {
	l := lists{fetched: time.Now()}
	fatal := func(err error) bool { return err != nil && !isMissing(err) && !isBad(err) }
	if ver == 1 {
		var src map[string]struct {
			Name string `json:"name"`
		}
		if err := c.get(ctx, "sources", &src); fatal(err) {
			return l, err
		} else if err == nil {
			for id, s := range src {
				l.sources = append(l.sources, option{ID: id, Label: clean(firstNonEmpty(s.Name, id), 64)})
			}
			sortOptionsByLabel(l.sources)
		}
		var ch map[string]struct {
			Name   string `json:"name"`
			Preset string `json:"preset"`
		}
		if err := c.get(ctx, "channels", &ch); fatal(err) {
			return l, err
		} else if err == nil {
			type ent struct {
				option
				preset int
			}
			var es []ent
			for id, s := range ch {
				p, _ := strconv.Atoi(s.Preset)
				es = append(es, ent{option{ID: id, Label: clean(firstNonEmpty(s.Name, id), 64)}, p})
			}
			sort.Slice(es, func(i, j int) bool {
				if es[i].preset != es[j].preset {
					return es[i].preset < es[j].preset
				}
				return strings.ToLower(es[i].Label) < strings.ToLower(es[j].Label)
			})
			for _, e := range es {
				if len(l.channels) < maxOptions {
					l.channels = append(l.channels, e.option)
				}
			}
		}
		return l, nil
	}

	var db struct {
		ChannelLists []struct {
			ID string `json:"id"`
		} `json:"channelLists"`
	}
	if err := c.get(ctx, "channeldb/tv", &db); fatal(err) {
		return l, err
	} else if err == nil && len(db.ChannelLists) > 0 {
		id := db.ChannelLists[0].ID
		for _, cl := range db.ChannelLists {
			if cl.ID == "all" {
				id = "all"
			}
		}
		var list struct {
			Channel []struct {
				CCID   json.Number `json:"ccid"`
				Name   string      `json:"name"`
				Preset string      `json:"preset"`
			} `json:"Channel"`
		}
		if err := c.get(ctx, "channeldb/tv/channelLists/"+url.PathEscape(id), &list); fatal(err) {
			return l, err
		} else if err == nil {
			l.channelListID = id
			type ent struct {
				option
				preset int
			}
			var es []ent
			for _, ch := range list.Channel {
				if _, err := ch.CCID.Int64(); err != nil {
					continue
				}
				p, _ := strconv.Atoi(ch.Preset)
				es = append(es, ent{option{ID: ch.CCID.String(), Label: clean(firstNonEmpty(ch.Name, ch.CCID.String()), 64)}, p})
			}
			sort.SliceStable(es, func(i, j int) bool { return es[i].preset < es[j].preset })
			for _, e := range es {
				if len(l.channels) < maxOptions {
					l.channels = append(l.channels, e.option)
				}
			}
		}
	}

	var apps struct {
		Applications []struct {
			Label  string          `json:"label"`
			Intent json.RawMessage `json:"intent"`
		} `json:"applications"`
	}
	if err := c.get(ctx, "applications", &apps); fatal(err) {
		return l, err
	} else if err == nil {
		l.hasApps = true
		seen := map[string]bool{}
		for _, a := range apps.Applications {
			id := intentID(a.Intent)
			if id == "" || seen[id] || len(l.apps) >= maxOptions {
				continue
			}
			seen[id] = true
			l.apps = append(l.apps, appEntry{ID: id, Label: clean(firstNonEmpty(a.Label, id), 64), Intent: a.Intent})
		}
		sort.SliceStable(l.apps, func(i, j int) bool {
			a, b := strings.ToLower(l.apps[i].Label), strings.ToLower(l.apps[j].Label)
			if a != b {
				return a < b
			}
			return l.apps[i].ID < l.apps[j].ID
		})
	}

	var pw struct {
		Power string `json:"power"`
	}
	if err := c.get(ctx, "ambilight/power", &pw); fatal(err) {
		return l, err
	} else if err == nil {
		l.ambilight = true
		var st struct {
			Supported []struct {
				Name     string   `json:"styleName"`
				Settings []string `json:"menuSettings"`
			} `json:"supportedStyles"`
		}
		if err := c.get(ctx, "ambilight/supportedstyles", &st); fatal(err) {
			return l, err
		} else if err == nil {
			for _, s := range st.Supported {
				if s.Name == "" || strings.EqualFold(s.Name, "OFF") || strings.Contains(s.Name, "/") {
					continue
				}
				if len(s.Settings) == 0 {
					l.styles = append(l.styles, option{ID: s.Name})
					continue
				}
				for _, m := range s.Settings {
					if m != "" && !strings.Contains(m, "/") {
						l.styles = append(l.styles, option{ID: s.Name + "/" + m})
					}
				}
			}
			if len(l.styles) > maxOptions {
				l.styles = l.styles[:maxOptions]
			}
		}
	}
	return l, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// intentID names an app by the component of its intent: package/class.
func intentID(intent json.RawMessage) string {
	var in struct {
		Component struct {
			Package string `json:"packageName"`
			Class   string `json:"className"`
		} `json:"component"`
	}
	if json.Unmarshal(intent, &in) != nil || in.Component.Package == "" {
		return ""
	}
	return in.Component.Package + "/" + in.Component.Class
}

func isBad(err error) bool {
	return err != nil && strings.Contains(err.Error(), errBadResponse.Error())
}

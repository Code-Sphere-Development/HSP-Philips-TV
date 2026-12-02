package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// storeFile lists the paired TVs in the plugin's data directory. It holds
// the long-lived credentials of the pairing (device ID and auth key), so it
// is written atomically with mode 0600.
const storeFile = "tvs.json"

// features are the parts a TV was seen to offer; they are kept so the
// capabilities stay the same while the TV is off.
type features struct {
	Sources   bool `json:"sources,omitempty"`
	Channels  bool `json:"channels,omitempty"`
	Apps      bool `json:"apps,omitempty"`
	Ambilight bool `json:"ambilight,omitempty"`
	Styles    bool `json:"styles,omitempty"`
}

// storedTV is one record of tvs.json.
type storedTV struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Model       string   `json:"model,omitempty"`
	Software    string   `json:"software,omitempty"`
	Host        string   `json:"host"`
	Secure      bool     `json:"secure"`
	Ver         int      `json:"ver"`
	User        string   `json:"user,omitempty"`
	AuthKey     string   `json:"auth_key,omitempty"`
	Fingerprint string   `json:"fingerprint,omitempty"`
	Features    features `json:"features"`
}

type storedList struct {
	TVs []storedTV `json:"tvs"`
}

// store persists the paired TVs. A zero dir means no storage.
type store struct{ dir string }

func (s store) path() string { return filepath.Join(s.dir, storeFile) }

// validate checks a record read from disk; the file may be edited by hand.
func (r storedTV) validate() error {
	switch {
	case !strings.HasPrefix(r.ID, "tv-") || len(r.ID) > 40:
		return errors.New("invalid ID")
	case validHost(r.Host) != nil:
		return errors.New("invalid host")
	case r.Ver < 1 || r.Ver > 6:
		return errors.New("invalid API version")
	case r.Secure && (r.User == "" || r.AuthKey == ""):
		return errors.New("credentials missing")
	}
	return nil
}

// load reads the list. A missing file is an empty list; invalid and repeated
// records are skipped and reported in skipped ("#<n>: reason", no values).
func (s store) load() (tvs []storedTV, skipped []string, err error) {
	if s.dir == "" {
		return nil, nil, nil
	}
	raw, err := os.ReadFile(s.path())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	var l storedList
	if err := json.Unmarshal(raw, &l); err != nil {
		return nil, nil, fmt.Errorf("%s is not valid JSON", storeFile)
	}
	seen := map[string]bool{}
	for i, r := range l.TVs {
		err := r.validate()
		if err == nil && seen[r.ID] {
			err = errors.New("ID repeated")
		}
		if err != nil {
			skipped = append(skipped, fmt.Sprintf("#%d: %v", i+1, err))
			continue
		}
		seen[r.ID] = true
		tvs = append(tvs, r)
	}
	return tvs, skipped, nil
}

// save writes the list atomically (temporary file in the same directory,
// synced, then renamed) with mode 0600, sorted by name.
func (s store) save(tvs []storedTV) error {
	if s.dir == "" {
		return errors.New("no data directory")
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	sorted := append([]storedTV(nil), tvs...)
	sort.Slice(sorted, func(i, j int) bool {
		a, b := strings.ToLower(sorted[i].Name), strings.ToLower(sorted[j].Name)
		if a != b {
			return a < b
		}
		return sorted[i].ID < sorted[j].ID
	})
	raw, err := json.MarshalIndent(storedList{TVs: sorted}, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dir, storeFile+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after the rename
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(raw, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.path())
}

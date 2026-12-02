package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const (
	defaultPollSeconds = 10
	minPollSeconds     = 3
	maxPollSeconds     = 300
)

// config is the plugin configuration (plugin/schema.json), defaults applied.
type config struct{ PollSeconds int }

func (c config) pollEvery() time.Duration { return time.Duration(c.PollSeconds) * time.Second }

func parseConfig(raw json.RawMessage) (config, error) {
	var in struct {
		PollSeconds *int `json:"poll_seconds"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return config{}, errors.New("configuration is not a JSON object of the expected shape")
		}
	}
	c := config{PollSeconds: defaultPollSeconds}
	if in.PollSeconds != nil {
		if *in.PollSeconds < minPollSeconds || *in.PollSeconds > maxPollSeconds {
			return config{}, fmt.Errorf("poll_seconds must be between %d and %d", minPollSeconds, maxPollSeconds)
		}
		c.PollSeconds = *in.PollSeconds
	}
	return c, nil
}

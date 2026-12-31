package config

import (
	"strings"
	"time"
)

const (
	// defaultNewsPublishAt is the default dashboard.news.publish_at.
	defaultNewsPublishAt = 6 * time.Hour
	// defaultNewsWindowH is the default dashboard.news.window_h.
	defaultNewsWindowH = 24
	// maxNewsWindowH is the longest period one edition may cover: 7 days.
	maxNewsWindowH = 7 * hoursPerDay
	// newsClockLayout is the form of dashboard.news.publish_at.
	newsClockLayout = "15:04"
)

// DashboardNewsConfig is dashboard.news, the Hive News section: a daily
// summary of what was finished and what is being worked on in every project
// (hivecommons/hive#28901).
type DashboardNewsConfig struct {
	// Enabled turns the section and its daily edition on. Default true.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// PublishAt is the time of day an edition is made, as HH:MM on a 24 hour
	// clock in the hive's own time zone. Empty or not a time means 06:00.
	PublishAt string `yaml:"publish_at,omitempty" json:"publish_at,omitempty"`
	// WindowH is how many hours an edition looks back. 0 means the default
	// (24); at most 168.
	WindowH int `yaml:"window_h,omitempty" json:"window_h,omitempty"`
}

// NewsEnabled is the effective dashboard.news.enabled.
func (c *Config) NewsEnabled() bool {
	return c != nil && (c.Dashboard.News.Enabled == nil || *c.Dashboard.News.Enabled)
}

// NewsPublishAt is the effective dashboard.news.publish_at, since midnight.
func (c *Config) NewsPublishAt() time.Duration {
	if c != nil {
		if t, err := time.Parse(newsClockLayout, strings.TrimSpace(c.Dashboard.News.PublishAt)); err == nil {
			return time.Duration(t.Hour())*time.Hour + time.Duration(t.Minute())*time.Minute
		}
	}
	return defaultNewsPublishAt
}

// NewsWindow is the effective dashboard.news.window_h.
func (c *Config) NewsWindow() time.Duration {
	h := defaultNewsWindowH
	if c != nil && c.Dashboard.News.WindowH > 0 {
		h = min(c.Dashboard.News.WindowH, maxNewsWindowH)
	}
	return time.Duration(h) * time.Hour
}

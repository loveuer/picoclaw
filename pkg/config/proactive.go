package config

type ProactiveConfig struct {
	Targets  []NotificationTarget `json:"targets,omitempty"`
	Briefing BriefingConfig       `json:"briefing,omitzero"`
}
type NotificationTarget struct {
	Channel  string `json:"channel"`
	SenderID string `json:"sender_id"`
}
type BriefingConfig struct {
	Enabled    *bool    `json:"enabled,omitempty"`
	Time       string   `json:"time,omitempty"`
	Frequency  string   `json:"frequency,omitempty"`
	City       string   `json:"city,omitempty"`
	NewsTopics []string `json:"news_topics,omitempty"`
	NewsLimit  *int     `json:"news_limit,omitempty"`
}

package salopulse

type Envelope map[string]any

type SDKInfo struct {
	Version  string `json:"version"`
	Platform string `json:"platform"`
}

type Event struct {
	Type     string         `json:"type"`
	Data     map[string]any `json:"data"`
	Envelope Envelope       `json:"envelope"`
}

type batch struct {
	Events []*Event `json:"events"`
}

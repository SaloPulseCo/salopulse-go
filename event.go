package salopulse

// Envelope is attached to every event. It mirrors the Ruby SDK's build_event
// envelope and the shared wire-protocol contract. Fields are pointers / omitted
// where the contract permits null so the JSON shape matches byte-for-byte with
// the reference SDK (compact: nil fields are omitted).
//
// The envelope is represented as a map so we can conditionally include keys
// (request_id, database_dialect) exactly like the Ruby SDK's .compact does.
type Envelope map[string]any

// SDKInfo is the nested sdk{} object in the envelope.
type SDKInfo struct {
	Version  string `json:"version"`
	Platform string `json:"platform"`
}

// Event is the top-level wire object: { "type", "data", "envelope" }.
type Event struct {
	Type     string         `json:"type"`
	Data     map[string]any `json:"data"`
	Envelope Envelope       `json:"envelope"`
}

// batch is the request body shape: { "events": [...] }.
type batch struct {
	Events []*Event `json:"events"`
}

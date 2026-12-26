package flaps

import "time"

// LogsResponse is the JSON:API document of GET /api/v1/apps/{app}/logs, as
// fly-go decodes it.
type LogsResponse struct {
	Data []LogRecord `json:"data"`
	Meta LogsMeta    `json:"meta"`
}

// LogsMeta carries the cursor of the next page: the time of the last entry, in
// nanoseconds.
type LogsMeta struct {
	NextToken string `json:"next_token"`
}

// LogRecord is one entry of a LogsResponse.
type LogRecord struct {
	ID         string   `json:"id"`
	Type       string   `json:"type"`
	Attributes LogEntry `json:"attributes"`
}

// LogEntry is a line a machine wrote.
type LogEntry struct {
	Timestamp string  `json:"timestamp"`
	Message   string  `json:"message"`
	Level     string  `json:"level"`
	Instance  string  `json:"instance"`
	Region    string  `json:"region"`
	Meta      LogMeta `json:"meta"`
}

// LogMeta says where a line comes from; its provider is app for what the
// machine's own process writes.
type LogMeta struct {
	Instance string   `json:"instance"`
	Region   string   `json:"region"`
	Event    LogEvent `json:"event"`
}

// LogEvent names what made an entry.
type LogEvent struct {
	Provider string `json:"provider"`
}

// NewLogRecord is the entry of a line that a machine's process wrote.
func NewLogRecord(id string, at time.Time, text, instance, region string) LogRecord {
	return LogRecord{ID: id, Type: "log", Attributes: LogEntry{
		Timestamp: at.UTC().Format(time.RFC3339Nano), Message: text, Level: "info", Instance: instance, Region: region,
		Meta: LogMeta{Instance: instance, Region: region, Event: LogEvent{Provider: "app"}},
	}}
}

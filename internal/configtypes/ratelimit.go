package configtypes

import (
	"encoding/json"
	"fmt"
)

// RateLimit configures client command rate limits.
type RateLimit struct {
	Action        string                 `mapstructure:"action" default:"reject" json:"action" envconfig:"action" yaml:"action" toml:"action" expose:"full" doc:"What a command refused by a command rate limit gets, unless the limit sets its own <<action>>: <<reject>> (default) answers it with error <<111>> (too many requests), <<disconnect>> disconnects the connection with code <<3013>> (too many requests). Rejecting suits quotas a client is expected to hit and handle; disconnecting suits protection, where answering every command over the limit still costs reading and replying to it."`
	ClientCommand ClientCommandRateLimit `mapstructure:"client_command" json:"client_command" envconfig:"client_command" yaml:"client_command" toml:"client_command" doc:"Per-connection in-memory rate limits for client commands."`
}

// ClientCommandRateLimit limits the rate of commands per connection.
type ClientCommandRateLimit struct {
	Enabled bool            `mapstructure:"enabled" json:"enabled" envconfig:"enabled" yaml:"enabled" toml:"enabled" doc:"Enables per-connection rate limiting of client commands."`
	Total   BucketContainer `mapstructure:"total" json:"total" envconfig:"total" yaml:"total" toml:"total" doc:"Rate limit applied to the total number of commands of all types on a connection."`
}

// BucketContainer is one rate limit: its buckets, and what a command it
// refuses gets.
type BucketContainer struct {
	Enabled bool    `mapstructure:"enabled" json:"enabled" envconfig:"enabled" yaml:"enabled" toml:"enabled" doc:"Enables this rate limit."`
	Buckets Buckets `json:"buckets" mapstructure:"buckets" envconfig:"buckets" yaml:"buckets" toml:"buckets" doc:"Token buckets defining the allowed rate. All listed buckets must allow a request for it to pass, letting you combine limits like 100/sec and 1000/min."`
	Action  string  `mapstructure:"action" json:"action" envconfig:"action" yaml:"action" toml:"action" expose:"full" doc:"What a command refused by this limit gets: <<reject>> answers it with error <<111>> (too many requests), <<disconnect>> disconnects the connection with code <<3013>> (too many requests). Empty uses <<client.rate_limit.action>>."`
}

// Rate limit actions: what a command refused by a rate limit gets.
const (
	// RateLimitActionReject answers the command with error 111.
	RateLimitActionReject = "reject"
	// RateLimitActionDisconnect disconnects the connection with code 3013.
	RateLimitActionDisconnect = "disconnect"
)

// RateLimitActions are the valid values of an action.
var RateLimitActions = []string{RateLimitActionReject, RateLimitActionDisconnect}

// Disconnects reports whether a command refused by this limit disconnects the
// connection: its own action, or defaultAction when it has none.
func (c BucketContainer) Disconnects(defaultAction string) bool {
	action := c.Action
	if action == "" {
		action = defaultAction
	}
	return action == RateLimitActionDisconnect
}

type Buckets []Bucket

// Decode to implement the envconfig.Decoder interface
func (d *Buckets) Decode(value string) error {
	// If the source is a string and the target is a slice, try to parse it as JSON.
	var items Buckets
	err := json.Unmarshal([]byte(value), &items)
	if err != nil {
		return fmt.Errorf("error parsing items from JSON: %v", err)
	}
	*d = items
	return nil
}

type Bucket struct {
	// Interval of throttling.
	Interval Duration `json:"interval" mapstructure:"interval" envconfig:"interval" yaml:"interval" toml:"interval" doc:"Time window over which the rate is counted, e.g. <<1s>> or <<1m>>."`
	// Rate is how many requests allowed in Interval.
	Rate int64 `json:"rate" mapstructure:"rate" envconfig:"rate" yaml:"rate" toml:"rate" doc:"Maximum number of operations allowed within the interval."`
}

// String constructs name of bucket.
func (b Bucket) String() string {
	return fmt.Sprintf("%d_per_%s", b.Rate, b.Interval)
}

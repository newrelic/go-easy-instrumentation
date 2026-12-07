package usage

import (
	"os"
	"strconv"
)

// enabledEnvVar disables usage reporting when set to a false value.
const enabledEnvVar = "NEW_RELIC_USAGE_REPORTING_ENABLED"

// usageEndpoint is the URL usage data is posted to. It is deliberately empty in
// source and set at build time:
//
//	go build -ldflags "-X github.com/newrelic/go-easy-instrumentation/internal/usage.usageEndpoint=<url>"
//
// A build that does not set it reports nothing.
var usageEndpoint string

// endpoint returns the URL usage data is posted to, or "" if this build has
// none.
func endpoint() string {
	return usageEndpoint
}

// Enabled reports whether usage reporting is turned on for this run.
//
// Reporting is off when this build has no endpoint. Otherwise it is on by
// default and is disabled by setting enabledEnvVar to a false value. A value
// that cannot be parsed as a boolean also disables reporting: someone who set
// the variable at all meant to change something, and declining to send data is
// the safer way to interpret that.
func Enabled() bool {
	if endpoint() == "" {
		return false
	}

	raw := os.Getenv(enabledEnvVar)
	if raw == "" {
		return true
	}

	on, err := strconv.ParseBool(raw)
	if err != nil {
		return false
	}

	return on
}

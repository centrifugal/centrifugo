package config

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/centrifugal/centrifugo/v6/internal/configtypes"
)

// validateRateLimit validates client.rate_limit: its action and the total
// limit of client_command.
func validateRateLimit(c configtypes.RateLimit) error {
	if err := validateRateLimitAction(c.Action); err != nil {
		return fmt.Errorf("error validating client.rate_limit: %w", err)
	}
	if err := validateBucketContainer(c.ClientCommand.Total); err != nil {
		return fmt.Errorf("error validating client command rate limit: error validating total bucket: %w", err)
	}
	if c.ClientCommand.Total.Enabled && len(c.ClientCommand.Total.Buckets) == 0 {
		return errors.New("error validating client command rate limit: total is enabled but has no buckets")
	}
	return nil
}

func validateRateLimitAction(action string) error {
	if action != "" && !slices.Contains(configtypes.RateLimitActions, action) {
		return fmt.Errorf("unknown action %q, possible values: %s", action, strings.Join(configtypes.RateLimitActions, ", "))
	}
	return nil
}

func validateBucketContainer(c configtypes.BucketContainer) error {
	if err := validateRateLimitAction(c.Action); err != nil {
		return err
	}
	for _, b := range c.Buckets {
		if b.Interval == 0 {
			return errors.New("bucket interval not set")
		}
		if b.Interval.ToDuration() < time.Second {
			return errors.New("bucket interval can't be less than 1 second")
		}
		if b.Interval.ToDuration() > time.Hour {
			return errors.New("bucket interval can't be greater than 1 hour")
		}
		if b.Rate == 0 {
			return errors.New("bucket rate not set")
		}
		if b.Rate < 0 {
			return errors.New("bucket rate can't be negative")
		}
		if b.Rate > int64(b.Interval.ToDuration()) {
			return errors.New("bucket rate can't be more than one per nanosecond")
		}
	}
	return nil
}

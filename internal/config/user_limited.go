package config

import (
	"fmt"
	"strings"

	"github.com/centrifugal/centrifugo/v6/internal/configtypes"
)

// userLimitedChannelWarnings describes, for each namespace with
// allow_user_limited_channels, what its *_for_client options let a client do
// in user-limited channels it is not listed in. The user list in a
// user-limited channel name is checked only on subscribe. This is intended:
// in an inbox, for example, anyone publishes to inbox:#42 while only user 42
// subscribes. So the warning only describes the access and does not suggest
// other options.
//
// An option is reported only when it actually gives access, see
// userLimitedChannelAccess. In insecure client mode every client may do
// everything anyway, so nothing is reported.
func userLimitedChannelWarnings(cfg Config) []string {
	if cfg.Client.Insecure {
		return nil
	}
	var warnings []string
	check := func(path string, opts configtypes.ChannelOptions) {
		if !opts.UserLimitedChannels {
			return
		}
		authenticated, anonymous := userLimitedChannelAccess(opts)
		if len(authenticated) == 0 && len(anonymous) == 0 {
			return
		}
		msg := path + ": user-limited channels restrict only subscribing."
		if len(authenticated) > 0 {
			msg += " " + describeClientAccess("any authenticated client", authenticated)
		}
		if len(anonymous) > 0 {
			msg += " " + describeClientAccess("any client, including anonymous,", anonymous)
		}
		warnings = append(warnings, msg)
	}
	check("channel.without_namespace", cfg.Channel.WithoutNamespace)
	for _, ns := range cfg.Channel.Namespaces {
		check(fmt.Sprintf("channel.namespaces[%s]", ns.Name), ns.ChannelOptions)
	}
	return warnings
}

// clientAccess is one thing a client can do in a user-limited channel it is
// not listed in, with the options that allow it.
type clientAccess struct {
	options []string
	action  string
}

// userLimitedChannelAccess returns what the *_for_client options of a
// namespace let a client do in user-limited channels it is not listed in,
// split by whether anonymous clients can do it too. It follows the checks in
// internal/client/handler.go, which return before reading a *_for_client
// option when the operation is not available or a proxy decides on it.
func userLimitedChannelAccess(opts configtypes.ChannelOptions) (authenticated, anonymous []clientAccess) {
	// A publish goes only into stream namespaces. A publish proxy or a
	// subscribe stream proxy decides on it before allow_publish_for_client is
	// read: with a subscribe stream proxy a client publishes only into a
	// stream it is subscribed to.
	publishEffective := (opts.SubscriptionType == "" || opts.SubscriptionType == "stream") &&
		!opts.PublishProxyEnabled && !opts.SubscribeStreamProxyEnabled

	for _, o := range []struct {
		forClient, forAnonymous bool
		// effective is false when the handler never reads the option.
		effective                       bool
		option, anonymousOption, action string
	}{
		{opts.PublishForClient, opts.PublishForAnonymous, publishEffective,
			"allow_publish_for_client", "allow_publish_for_anonymous", "publish into"},
		{opts.PresenceForClient, opts.PresenceForAnonymous, opts.Presence,
			"allow_presence_for_client", "allow_presence_for_anonymous", "read presence of"},
		{opts.HistoryForClient, opts.HistoryForAnonymous, opts.HistorySize > 0 && opts.HistoryTTL > 0,
			"allow_history_for_client", "allow_history_for_anonymous", "read history of"},
		{opts.Map.AllowPublishForClient, opts.Map.AllowPublishForAnonymous, !opts.Map.PublishProxyEnabled,
			"map.allow_publish_for_client", "map.allow_publish_for_anonymous", "write map keys into"},
		{opts.Map.AllowRemoveForClient, opts.Map.AllowRemoveForAnonymous, !opts.Map.RemoveProxyEnabled,
			"map.allow_remove_for_client", "map.allow_remove_for_anonymous", "remove map keys from"},
	} {
		if !o.forClient || !o.effective {
			continue
		}
		if o.forAnonymous {
			anonymous = append(anonymous, clientAccess{options: []string{o.option, o.anonymousOption}, action: o.action})
		} else {
			authenticated = append(authenticated, clientAccess{options: []string{o.option}, action: o.action})
		}
	}
	return authenticated, anonymous
}

// describeClientAccess returns a sentence such as "Because
// allow_publish_for_client and allow_history_for_client are on, any
// authenticated client can publish into, and read history of, user-limited
// channels it is not listed in."
func describeClientAccess(who string, access []clientAccess) string {
	var options, actions []string
	for _, a := range access {
		options = append(options, a.options...)
		actions = append(actions, a.action)
	}
	verb := "are"
	if len(options) == 1 {
		verb = "is"
	}
	what := actions[0]
	if n := len(actions); n > 1 {
		what = strings.Join(actions[:n-1], ", ") + ", and " + actions[n-1] + ","
	}
	return fmt.Sprintf("Because %s %s on, %s can %s user-limited channels it is not listed in.",
		joinWithAnd(options), verb, who, what)
}

// joinWithAnd joins words as "a", "a and b" or "a, b, and c".
func joinWithAnd(words []string) string {
	if len(words) <= 2 {
		return strings.Join(words, " and ")
	}
	return strings.Join(words[:len(words)-1], ", ") + ", and " + words[len(words)-1]
}

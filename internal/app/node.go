package app

import (
	"os"
	"strconv"
	"strings"

	"github.com/centrifugal/centrifugo/v6/internal/build"
	"github.com/centrifugal/centrifugo/v6/internal/config"
	"github.com/centrifugal/centrifugo/v6/internal/logging"

	"github.com/centrifugal/centrifuge"
)

// centrifugeNodeConfig builds the node config from options.
func (a *App) centrifugeNodeConfig() centrifuge.Config {
	version := build.Version
	cfgContainer := a.container
	appCfg := cfgContainer.Config()
	cfg := centrifuge.Config{}
	cfg.Version = version + " " + strings.ToUpper(edition)
	cfg.Metrics = centrifuge.MetricsConfig{
		MetricsNamespace:                     "centrifugo",
		EnableRecoveredPublicationsHistogram: appCfg.Prometheus.RecoveredPublicationsHistogram,
		EnablePublicationWriteLagHistogram:   appCfg.Prometheus.PublicationWriteLagHistogram,
		EnableNativeHistograms:               appCfg.Prometheus.NativeHistograms,
		RegistererGatherer:                   a.metricsRegistry,
	}
	cfg.Name = nodeName(appCfg)
	cfg.ChannelMaxLength = appCfg.Channel.MaxLength
	cfg.ClientPresenceUpdateInterval = appCfg.Client.PresenceUpdateInterval.ToDuration()
	cfg.ClientExpiredCloseDelay = appCfg.Client.ExpiredCloseDelay.ToDuration()
	cfg.ClientExpiredSubCloseDelay = appCfg.Client.ExpiredSubCloseDelay.ToDuration()
	cfg.ClientStaleCloseDelay = appCfg.Client.StaleCloseDelay.ToDuration()
	cfg.ClientQueueMaxSize = appCfg.Client.QueueMaxSize
	cfg.ClientChannelLimit = appCfg.Client.ChannelLimit
	cfg.ClientChannelPositionCheckDelay = appCfg.Client.ChannelPositionCheckDelay.ToDuration()
	cfg.ClientChannelPositionMaxTimeLag = appCfg.Client.ChannelPositionMaxTimeLag.ToDuration()
	cfg.UserConnectionLimit = appCfg.Client.UserConnectionLimit
	cfg.NodeInfoMetricsAggregateInterval = appCfg.Node.InfoMetricsAggregateInterval.ToDuration()
	cfg.HistoryMaxPublicationLimit = appCfg.Client.HistoryMaxPublicationLimit
	cfg.RecoveryMaxPublicationLimit = appCfg.Client.RecoveryMaxPublicationLimit
	cfg.Map.GetMapChannelOptions = func(channel string) centrifuge.MapChannelOptions {
		_, _, chOpts, ok, err := cfgContainer.ChannelOptions(channel)
		if err != nil || !ok {
			return centrifuge.MapChannelOptions{}
		}
		var mode centrifuge.MapMode
		switch chOpts.Map.Mode {
		case "ephemeral":
			mode = centrifuge.MapModeEphemeral
		case "recoverable":
			mode = centrifuge.MapModeRecoverable
		case "persistent":
			mode = centrifuge.MapModePersistent
		}
		return centrifuge.MapChannelOptions{
			Mode:                              mode,
			KeyTTL:                            chOpts.Map.KeyTTL.ToDuration(),
			StreamSize:                        chOpts.Map.StreamSize,
			StreamTTL:                         chOpts.Map.StreamTTL.ToDuration(),
			MetaTTL:                           chOpts.Map.MetaTTL.ToDuration(),
			MetaTTLInitial:                    chOpts.Map.MetaTTLInitial.ToDuration(),
			DefaultPageSize:                   chOpts.Map.DefaultPageSize,
			MinPageSize:                       chOpts.Map.MinPageSize,
			MaxPageSize:                       chOpts.Map.MaxPageSize,
			LiveTransitionMaxPublicationLimit: chOpts.Map.LiveTransitionMaxPublicationLimit,
			SubscribeCatchUpTimeout:           chOpts.Map.SubscribeCatchUpTimeout.ToDuration(),
		}
	}
	hasSharedPoll := appCfg.Channel.WithoutNamespace.SubscriptionType == "shared_poll"
	if !hasSharedPoll {
		for _, ns := range appCfg.Channel.Namespaces {
			if ns.SubscriptionType == "shared_poll" {
				hasSharedPoll = true
				break
			}
		}
	}
	if hasSharedPoll {
		cfg.SharedPoll.ConcurrencyLimit = appCfg.SharedPoll.ConcurrencyLimit
		cfg.SharedPoll.GetSharedPollChannelOptions = func(channel string) (centrifuge.SharedPollChannelOptions, bool) {
			_, _, chOpts, ok, err := cfgContainer.ChannelOptions(channel)
			if err != nil || !ok {
				return centrifuge.SharedPollChannelOptions{}, false
			}
			if chOpts.SubscriptionType != "shared_poll" {
				return centrifuge.SharedPollChannelOptions{}, false
			}
			return centrifuge.SharedPollChannelOptions{
				MaxKeysPerConnection:   chOpts.SharedPoll.MaxKeysPerConnection,
				RefreshInterval:        chOpts.SharedPoll.RefreshInterval.ToDuration(),
				RefreshBatchSize:       chOpts.SharedPoll.RefreshBatchSize,
				Mode:                   chOpts.SharedPoll.Mode,
				ChannelShutdownDelay:   chOpts.SharedPoll.ChannelShutdownDelay.ToDuration(),
				TrackExpiredExtraDelay: chOpts.SharedPoll.TrackExpiredExtraDelay.ToDuration(),
				PublishEnabled:         chOpts.SharedPoll.PublishEnabled,
			}, true
		}
	}
	cfg.HistoryMetaTTL = appCfg.Channel.HistoryMetaTTL.ToDuration()
	cfg.HistoryMetaTTLInitial = appCfg.Channel.HistoryMetaTTLInitial.ToDuration()
	cfg.ClientConnectIncludeServerTime = appCfg.Client.ConnectIncludeServerTime
	cfg.LogLevel = logging.CentrifugeLogLevel(strings.ToLower(appCfg.Log.Level))
	cfg.LogHandler = a.logHandler
	if appCfg.Client.ConnectCodeToUnidirectionalDisconnect.Enabled {
		uniCodeTransforms := make(map[uint32]centrifuge.Disconnect)
		for _, transform := range appCfg.Client.ConnectCodeToUnidirectionalDisconnect.Transforms {
			uniCodeTransforms[transform.Code] = centrifuge.Disconnect{Code: transform.To.Code, Reason: transform.To.Reason}
		}
		cfg.UnidirectionalCodeToDisconnect = uniCodeTransforms
	}
	return cfg
}

// nodeName returns a name for this Centrifugo node. If no name provided
// in configuration then it constructs node name based on hostname and port
func nodeName(cfg config.Config) string {
	name := cfg.Node.Name
	if name != "" {
		return name
	}
	port := strconv.Itoa(cfg.HTTP.Port)
	var hostname string
	hostname, err := os.Hostname()
	if err != nil {
		hostname = "?"
	}
	return hostname + "_" + port
}

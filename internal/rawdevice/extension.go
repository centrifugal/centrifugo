package rawdevice

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/centrifugal/centrifugo/v6/internal/app"
	"github.com/centrifugal/centrifugo/v6/internal/config"
	"github.com/centrifugal/centrifugo/v6/internal/origin"

	"github.com/rs/zerolog/log"
)

// Extension wires the raw device WebSocket endpoint into the App. It is a
// no-op unless raw_device.enabled is set.
type Extension struct {
	cfg     Config
	manager *manager
	handler *handler
	enabled bool
}

// New creates the raw device extension.
func New() *Extension {
	return &Extension{}
}

// Name returns the extension name shown in logs and errors.
func (e *Extension) Name() string {
	return "raw_device"
}

// Setup replaces the node broker with the decorator and registers lifecycle
// cleanup. It runs before node.Run.
func (e *Extension) Setup(c *app.Components) error {
	// A restart with --watch-config-file reuses the extension instance, so
	// clear what a previous App set before checking whether it is enabled.
	e.cfg = Config{}
	e.manager = nil
	e.handler = nil
	e.enabled = false

	cfg := c.Container.Config()
	if !cfg.RawDevice.Enabled {
		return nil
	}
	runtimeCfg, err := configFromTypes(cfg.RawDevice)
	if err != nil {
		return err
	}
	if err := validateAggregateChannel(runtimeCfg, cfg); err != nil {
		return err
	}
	if err := validateReservedNamespaces(cfg); err != nil {
		return err
	}
	checkOrigin, err := newOriginChecker(runtimeCfg.AllowedOrigins)
	if err != nil {
		return err
	}
	if c.Broker == nil {
		return errBrokerRequired
	}

	mgr := newManager(runtimeCfg)
	decorator := newBrokerDecorator(c.Broker, mgr)
	c.Node.SetBroker(decorator)
	upgrader := newUpgrader(checkOrigin)
	e.cfg = runtimeCfg
	e.manager = mgr
	e.handler = newHandler(runtimeCfg, mgr, c.Node, decorator, upgrader, checkOrigin)
	e.enabled = true

	lifecycle := c.Lifecycle()
	lifecycle.Go("rawdevice", func(ctx context.Context) {
		<-ctx.Done()
		mgr.closeAll(closeReasonShutdown)
	})
	lifecycle.OnStop("rawdevice", func(ctx context.Context) error {
		mgr.closeAll(closeReasonShutdown)
		return mgr.waitEmpty(ctx)
	})
	return nil
}

// ExtendMux registers the raw device endpoint on the external HTTP server.
func (e *Extension) ExtendMux(m *app.MuxContext) error {
	if !e.enabled {
		return nil
	}
	m.AddRoute(app.Route{
		Name:    "raw_device",
		Port:    app.PortExternal,
		Pattern: e.cfg.Path,
		Chain:   app.ChainNone,
		Handler: e.handler,
	})
	return nil
}

// validateAggregateChannel ensures the aggregation channel can only be
// subscribed by authorized clients through the private channel mechanism and
// does not collide with internal raw device channels.
func validateAggregateChannel(rd Config, cfg config.Config) error {
	if rd.AggregateChannel == "" {
		return nil
	}
	if cfg.Channel.PrivatePrefix == "" {
		return fmt.Errorf("raw_device.aggregate_channel %q requires channel.private_prefix so only authorized subscribers can subscribe", rd.AggregateChannel)
	}
	if !strings.HasPrefix(rd.AggregateChannel, cfg.Channel.PrivatePrefix) {
		return fmt.Errorf("raw_device.aggregate_channel %q must start with channel.private_prefix %q", rd.AggregateChannel, cfg.Channel.PrivatePrefix)
	}
	if rd.AggregateChannel == rd.AuthChannel {
		return fmt.Errorf("raw_device.aggregate_channel must not be the same as auth_channel")
	}
	if _, ok := rd.commandChannelDevice(rd.AggregateChannel); ok {
		return fmt.Errorf("raw_device.aggregate_channel must not match the command channel naming scheme")
	}
	return nil
}

// validateReservedNamespaces rejects namespaces which would route the raw
// device channels through a map broker and bypass the broker decorator.
func validateReservedNamespaces(cfg config.Config) error {
	for _, ns := range cfg.Channel.Namespaces {
		if ns.Name != "device" && ns.Name != "connection" {
			continue
		}
		if ns.SubscriptionType != "" && ns.SubscriptionType != "stream" {
			return fmt.Errorf("raw_device requires namespace %q to use subscription_type stream, got %q", ns.Name, ns.SubscriptionType)
		}
	}
	return nil
}

func newOriginChecker(allowedOrigins []string) (func(*http.Request) bool, error) {
	if slices.Contains(allowedOrigins, "*") {
		log.Warn().Msg("raw_device allowed_origins contains *, all origins are allowed")
	}
	checker, err := origin.NewPatternChecker(allowedOrigins)
	if err != nil {
		return nil, fmt.Errorf("allowed_origins: %w", err)
	}
	return checker.Check, nil
}

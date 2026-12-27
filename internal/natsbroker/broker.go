// Package natsbroker defines custom Nats Broker for Centrifuge library.
package natsbroker

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/centrifugal/centrifugo/v6/internal/configtypes"
	"github.com/centrifugal/centrifugo/v6/internal/tools"

	"github.com/centrifugal/centrifuge"
	"github.com/centrifugal/protocol"
	"github.com/nats-io/nats.go"
	"github.com/rs/zerolog/log"
)

type (
	// channelID is unique channel identifier in Nats.
	channelID string
)

type Config = configtypes.NatsBroker

type subWrapper struct {
	sub         *nats.Subscription
	origChannel string
}

// NatsBroker is a broker on top of Nats messaging system.
type NatsBroker struct {
	node   *centrifuge.Node
	config Config

	initConnOnce        sync.Once
	nc                  *nats.Conn
	subsMu              sync.RWMutex
	subs                map[channelID]subWrapper
	eventHandler        centrifuge.BrokerEventHandler
	controlEventHandler centrifuge.ControlEventHandler
	clientChannelPrefix string
	controlSubject      string
	nodeSubjectPrefix   string
	rawModeReplacer     *strings.Replacer
	rawModeDataCheck    func(channel string, data []byte) error
}

var _ centrifuge.Broker = (*NatsBroker)(nil)
var _ centrifuge.Controller = (*NatsBroker)(nil)

// New creates NatsBroker.
func New(n *centrifuge.Node, conf Config) (*NatsBroker, error) {
	b := &NatsBroker{
		node:                n,
		config:              conf,
		subs:                make(map[channelID]subWrapper),
		clientChannelPrefix: conf.Prefix + ".client.",
		controlSubject:      conf.Prefix + ".control",
		nodeSubjectPrefix:   conf.Prefix + ".node.",
	}
	if conf.RawMode.Enabled {
		log.Info().Str("raw_mode_prefix", conf.RawMode.Prefix).Msg("raw mode of Nats enabled")
		if len(conf.RawMode.ChannelReplacements) > 0 {
			var replacerArgs []string
			for k, v := range conf.RawMode.ChannelReplacements {
				replacerArgs = append(replacerArgs, k, v)
			}
			b.rawModeReplacer = strings.NewReplacer(replacerArgs...)
		}
	}
	return b, nil
}

// SetRawModeDataCheck sets a function to check the data of messages which come
// from Nats in raw mode. Such messages are published to Nats by other systems,
// so nothing has looked at them before: a message the function returns an
// error for is not delivered to subscribers. Must be called before the broker
// is used.
func (b *NatsBroker) SetRawModeDataCheck(check func(channel string, data []byte) error) {
	b.rawModeDataCheck = check
}

func (b *NatsBroker) controlChannel() channelID {
	return channelID(b.controlSubject)
}

func (b *NatsBroker) nodeChannel(nodeID string) channelID {
	return channelID(b.nodeSubjectPrefix + nodeID)
}

func (b *NatsBroker) clientChannel(ch string) channelID {
	if b.config.RawMode.Enabled {
		if b.rawModeReplacer != nil {
			ch = b.rawModeReplacer.Replace(ch)
		}
		return channelID(b.config.RawMode.Prefix + ch)
	}
	return channelID(b.clientChannelPrefix + ch)
}

// isInternalSubject tells whether the subject is one nodes use to exchange
// control messages.
//
// TODO: v7: add a separate Nats controller (controller.type "nats") with its own
// connection options and a required prefix (no default), and require an explicit
// controller in raw mode. The controller may still use the same Nats as the broker,
// so keep this check, for the prefix of the controller.
func (b *NatsBroker) isInternalSubject(subject string) bool {
	return subject == b.controlSubject || strings.HasPrefix(subject, b.nodeSubjectPrefix)
}

// isInternalChannel tells whether the channel maps to an internal subject. Only
// possible in raw mode, which has no namespace to separate channels from them.
func (b *NatsBroker) isInternalChannel(ch string) bool {
	return b.config.RawMode.Enabled && b.isInternalSubject(string(b.clientChannel(ch)))
}

func (b *NatsBroker) initConnection() error {
	var initErr error
	b.initConnOnce.Do(func() {
		url := b.config.URL
		if url == "" {
			url = nats.DefaultURL
		}
		options := []nats.Option{
			nats.ReconnectBufSize(-1),
			nats.MaxReconnects(-1),
			nats.Timeout(b.config.DialTimeout.ToDuration()),
			nats.FlusherTimeout(b.config.WriteTimeout.ToDuration()),
		}
		if b.config.TLS.Enabled {
			tlsConfig, err := b.config.TLS.ToGoTLSConfig("nats")
			if err != nil {
				initErr = fmt.Errorf("error creating TLS config: %w", err)
				return
			}
			options = append(options, nats.Secure(tlsConfig))
		}
		nc, err := nats.Connect(url, options...)
		if err != nil {
			initErr = fmt.Errorf("error connecting to %s: %w", tools.HideCredentials(url), tools.HideURL(err))
			return
		}
		b.nc = nc
	})
	return initErr
}

func (b *NatsBroker) RegisterControlEventHandler(h centrifuge.ControlEventHandler) error {
	b.controlEventHandler = h
	err := b.initConnection()
	if err != nil {
		return fmt.Errorf("error initializing nats connection: %w", err)
	}
	_, err = b.nc.Subscribe(string(b.controlChannel()), b.handleControl)
	if err != nil {
		return err
	}
	_, err = b.nc.Subscribe(string(b.nodeChannel(b.node.ID())), b.handleControl)
	if err != nil {
		return err
	}
	return nil
}

func (b *NatsBroker) RegisterEventHandler(h centrifuge.BrokerEventHandler) error {
	b.eventHandler = h
	err := b.initConnection()
	if err != nil {
		return fmt.Errorf("error initializing nats connection: %w", err)
	}
	log.Info().Str("broker", "nats").Str("url", tools.HideCredentials(b.config.URL)).Msg("broker running")
	return nil
}

// Close closes the connection. A broker closed before it connected never
// connects. It may be called more than once.
func (b *NatsBroker) Close(_ context.Context) error {
	b.initConnOnce.Do(func() {})
	b.nc.Close()
	return nil
}

func (b *NatsBroker) IsSupportedSubscribeChannel(ch string) bool {
	if b.isInternalChannel(ch) {
		return false
	}
	if b.config.AllowWildcards {
		return true
	}
	if strings.Contains(ch, "*") || strings.Contains(ch, ">") {
		return false
	}
	return true
}

func (b *NatsBroker) IsSupportedPublishChannel(ch string) bool {
	if b.isInternalChannel(ch) {
		return false
	}
	if strings.Contains(ch, "*") || strings.Contains(ch, ">") {
		return false
	}
	return true
}

// Publish - see Broker interface description.
func (b *NatsBroker) Publish(ctx context.Context, ch string, data []byte, opts centrifuge.PublishOptions) (centrifuge.PublishResult, error) {
	if !b.IsSupportedPublishChannel(ch) {
		// Wildcards and internal subjects are not supported.
		return centrifuge.PublishResult{}, centrifuge.ErrorBadRequest
	}
	if b.config.RawMode.Enabled {
		return centrifuge.PublishResult{}, b.nc.Publish(string(b.clientChannel(ch)), data)
	}
	byteMessage, err := encodePublication(ch, data, opts, b.nc.MaxPayload())
	if err != nil {
		return centrifuge.PublishResult{}, err
	}
	return centrifuge.PublishResult{}, b.nc.Publish(string(b.clientChannel(ch)), byteMessage)
}

// encodePublication leaves out the previous data, which is only for the delta, when
// NATS would refuse the message because of it. maxPayload 0: not known.
func encodePublication(ch string, data []byte, opts centrifuge.PublishOptions, maxPayload int64) ([]byte, error) {
	push := publicationPush(ch, data, opts)
	msg, err := push.MarshalCF()
	if err == nil && maxPayload > 0 && int64(len(msg)) > maxPayload && len(push.Pub.PrevData) > 0 {
		push.Pub.PrevData = nil
		return push.MarshalCF()
	}
	return msg, err
}

func publicationPush(ch string, data []byte, opts centrifuge.PublishOptions) *protocol.Push {
	tags := opts.Tags
	if opts.Epoch != "" {
		// Nodes of versions up to v6.10.6 take the epoch from the tag.
		tags = make(map[string]string, len(opts.Tags)+1)
		maps.Copy(tags, opts.Tags)
		tags[epochTagsKey] = opts.Epoch
	}
	return &protocol.Push{
		Channel: ch,
		Pub: &protocol.Publication{
			Data:  data,
			Info:  infoToProto(opts.ClientInfo),
			Tags:  tags,
			Delta: opts.UseDelta, // Will be cleaned up before passing to Node.
			Time:  time.Now().UnixMilli(),
			// Set for the fan-out of a PostgreSQL broker.
			Key:         opts.Key,
			Removed:     opts.Removed,
			Offset:      opts.Offset,
			Epoch:       opts.Epoch,
			PrevData:    opts.PrevData,
			PrevTags:    opts.PrevTags,
			TagsChanged: opts.PrevTags != nil,
		},
	}
}

// We experimentally support attaching epoch to publication.
const epochTagsKey = "__centrifugo_epoch"

func (b *NatsBroker) PublishWithStreamPosition(ch string, data []byte, opts centrifuge.PublishOptions, sp centrifuge.StreamPosition) error {
	if !b.IsSupportedPublishChannel(ch) {
		// Wildcards and internal subjects are not supported.
		return centrifuge.ErrorBadRequest
	}
	if b.config.RawMode.Enabled {
		// Do not support stream positions in raw mode.
		return centrifuge.ErrorBadRequest
	}
	// Copy: opts.Tags belongs to the caller and may be shared between
	// concurrent publishes (API broadcast passes one map to every channel).
	tags := make(map[string]string, len(opts.Tags)+1)
	maps.Copy(tags, opts.Tags)
	tags[epochTagsKey] = sp.Epoch
	push := &protocol.Push{
		Channel: ch,
		Pub: &protocol.Publication{
			Offset: sp.Offset,
			Data:   data,
			Info:   infoToProto(opts.ClientInfo),
			Tags:   tags,
			Delta:  opts.UseDelta, // Will be cleaned up before passing to Node.
		},
	}
	byteMessage, err := push.MarshalCF()
	if err != nil {
		return err
	}
	return b.nc.Publish(string(b.clientChannel(ch)), byteMessage)
}

// PublishControl - see Broker interface description.
func (b *NatsBroker) PublishControl(data []byte, nodeID, _ string) error {
	var channelID channelID
	if nodeID == "" {
		channelID = b.controlChannel()
	} else {
		channelID = b.nodeChannel(nodeID)
	}
	return b.nc.Publish(string(channelID), data)
}

// History ...
func (b *NatsBroker) History(ctx context.Context, _ string, _ centrifuge.HistoryOptions) ([]*centrifuge.Publication, centrifuge.StreamPosition, error) {
	return nil, centrifuge.StreamPosition{}, centrifuge.ErrorNotAvailable
}

// RemoveHistory ...
func (b *NatsBroker) RemoveHistory(ctx context.Context, _ string) error {
	return centrifuge.ErrorNotAvailable
}

func (b *NatsBroker) handleClientMessage(subject string, data []byte, sub *nats.Subscription) {
	if b.config.RawMode.Enabled {
		if b.isInternalSubject(subject) {
			// A wildcard subscription may match internal subjects too: control
			// messages must not be delivered to subscribers.
			return
		}
		b.subsMu.RLock()
		subWrap, ok := b.subs[channelID(sub.Subject)]
		b.subsMu.RUnlock()
		if !ok {
			return
		}
		channel := subWrap.origChannel
		if b.rawModeDataCheck != nil {
			if err := b.rawModeDataCheck(channel, data); err != nil {
				log.Info().Err(err).Str("channel", channel).Str("subject", subject).Msg("skip raw mode message: data validation failed")
				return
			}
		}
		_ = b.eventHandler.HandlePublication(
			channel,
			&centrifuge.Publication{Data: data, Channel: strings.TrimPrefix(subject, b.config.RawMode.Prefix)},
			centrifuge.StreamPosition{}, false, nil)
		return
	}

	var push protocol.Push
	err := push.UnmarshalCF(data)
	if err != nil {
		log.Error().Err(err).Msg("error unmarshal push from Nats")
		return
	}

	if push.Pub != nil {
		var subChannel = push.Channel
		var specificChannel string
		if b.config.AllowWildcards {
			subChannel = strings.TrimPrefix(sub.Subject, b.clientChannelPrefix)
			specificChannel = push.Channel
		}
		sp := centrifuge.StreamPosition{}
		if push.Pub.Epoch != "" {
			sp.Offset = push.Pub.Offset
			sp.Epoch = push.Pub.Epoch
		} else if push.Pub.Offset > 0 && push.Pub.Tags != nil {
			sp.Offset = push.Pub.Offset
			sp.Epoch = push.Pub.Tags[epochTagsKey]
		}
		// Strip the internal epoch tag so it isn't delivered to clients as if it
		// were an application tag (no-op when absent).
		delete(push.Pub.Tags, epochTagsKey)
		if len(push.Pub.Tags) == 0 {
			push.Pub.Tags = nil
		}
		delta := push.Pub.Delta
		push.Pub.Delta = false
		var prevPub *centrifuge.Publication
		if len(push.Pub.PrevData) > 0 {
			prevPub = &centrifuge.Publication{Data: push.Pub.PrevData}
			delta = true
		}
		_ = b.eventHandler.HandlePublication(subChannel, pubFromProto(push.Pub, specificChannel), sp, delta, prevPub)
	} else if push.Join != nil || push.Leave != nil {
		// Join/leave come over the presence manager's subjects now (see
		// presence.go): one from an older node is ignored.
	} else {
		log.Warn().Str("push", fmt.Sprintf("%v", &push)).Msg("unknown push from Nats")
	}
}

func (b *NatsBroker) handleClient(m *nats.Msg) {
	b.handleClientMessage(m.Subject, m.Data, m.Sub)
}

func (b *NatsBroker) handleControl(m *nats.Msg) {
	_ = b.controlEventHandler.HandleControl(m.Data)
}

// Subscribe - see Broker interface description.
func (b *NatsBroker) Subscribe(channels ...string) error {
	for _, ch := range channels {
		if !b.IsSupportedSubscribeChannel(ch) {
			// Internal subjects, and wildcards unless allowed, are not supported.
			return centrifuge.ErrorBadRequest
		}
		clientChannel := b.clientChannel(ch)
		b.subsMu.RLock()
		_, ok := b.subs[clientChannel]
		b.subsMu.RUnlock()
		if ok {
			continue
		}
		subscription, err := b.nc.Subscribe(string(clientChannel), b.handleClient)
		if err != nil {
			return err
		}
		b.subsMu.Lock()
		b.subs[clientChannel] = subWrapper{
			sub:         subscription,
			origChannel: ch,
		}
		b.subsMu.Unlock()
	}
	return nil
}

// Unsubscribe - see Broker interface description.
func (b *NatsBroker) Unsubscribe(channels ...string) error {
	for _, ch := range channels {
		clientChannel := b.clientChannel(ch)
		b.subsMu.RLock()
		subWrap, ok := b.subs[clientChannel]
		b.subsMu.RUnlock()
		if ok {
			err := subWrap.sub.Unsubscribe()
			if err != nil {
				return err
			}
			b.subsMu.Lock()
			delete(b.subs, clientChannel)
			b.subsMu.Unlock()
		}
	}
	return nil
}

func infoFromProto(v *protocol.ClientInfo) *centrifuge.ClientInfo {
	if v == nil {
		return nil
	}
	info := &centrifuge.ClientInfo{
		ClientID: v.GetClient(),
		UserID:   v.GetUser(),
	}
	if len(v.ConnInfo) > 0 {
		info.ConnInfo = v.ConnInfo
	}
	if len(v.ChanInfo) > 0 {
		info.ChanInfo = v.ChanInfo
	}
	return info
}

func infoToProto(v *centrifuge.ClientInfo) *protocol.ClientInfo {
	if v == nil {
		return nil
	}
	info := &protocol.ClientInfo{
		Client: v.ClientID,
		User:   v.UserID,
	}
	if len(v.ConnInfo) > 0 {
		info.ConnInfo = v.ConnInfo
	}
	if len(v.ChanInfo) > 0 {
		info.ChanInfo = v.ChanInfo
	}
	return info
}

func pubFromProto(pub *protocol.Publication, specificChannel string) *centrifuge.Publication {
	if pub == nil {
		return nil
	}
	prevTags := pub.GetPrevTags()
	if pub.GetTagsChanged() && prevTags == nil {
		prevTags = map[string]string{}
	}
	return &centrifuge.Publication{
		Offset:   pub.GetOffset(),
		Data:     pub.Data,
		Info:     infoFromProto(pub.GetInfo()),
		Channel:  specificChannel,
		Tags:     pub.GetTags(),
		Time:     pub.Time,
		Key:      pub.GetKey(),
		Removed:  pub.GetRemoved(),
		PrevTags: prevTags,
	}
}

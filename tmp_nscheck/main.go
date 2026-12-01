package main

import (
	"fmt"

	"github.com/centrifugal/centrifugo/v6/internal/config"
)

func main() {
	cfg, _, err := config.GetConfig(nil, "config.json")
	if err != nil {
		panic(err)
	}
	fmt.Println("private_prefix:", fmt.Sprintf("%q", cfg.Channel.PrivatePrefix))
	fmt.Println("namespace_boundary:", fmt.Sprintf("%q", cfg.Channel.NamespaceBoundary))
	fmt.Println("namespaces:", len(cfg.Channel.Namespaces))
	for _, ns := range cfg.Channel.Namespaces {
		fmt.Println("  -", ns.Name)
	}
	c, err := config.NewContainer(cfg)
	if err != nil {
		panic(err)
	}
	for _, ch := range []string{"$device:events", "device:events", "$device:auth"} {
		ns, rest, opts, ok, err := c.ChannelOptions(ch)
		fmt.Printf("%s => ns=%q rest=%q ok=%v err=%v allow_subscribe_for_client=%v\n", ch, ns, rest, ok, err, opts.SubscribeForClient)
	}
}

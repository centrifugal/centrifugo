package cli

import (
	"fmt"

	"github.com/centrifugal/centrifugo/v6/internal/config"
	"github.com/centrifugal/centrifugo/v6/internal/tools"

	"github.com/spf13/cobra"
)

// getServerConfig returns the config the server would run with when started in
// the same directory: like the server, it loads .env first.
func getServerConfig(cmd *cobra.Command, configFile string) (config.Config, config.Meta, error) {
	if _, err := tools.LoadDotEnv(); err != nil {
		return config.Config{}, config.Meta{}, fmt.Errorf("error loading .env file: %w", err)
	}
	return config.GetConfig(cmd, configFile)
}

// validateBaseConfig validates the config with references to environment
// variables replaced by their values, so the variables must be set.
func validateBaseConfig(baseFile string) error {
	conf, _, err := config.GetConfig(nil, baseFile)
	if err != nil {
		return err
	}
	return conf.Validate()
}

package config

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/centrifugal/centrifugo/v6/internal/config/envconfig"
	"github.com/centrifugal/centrifugo/v6/internal/configtypes"
)

// checkEnvConflicts returns an error when an option which refers to an
// environment variable in the configuration file is also set with its own
// variable, such as CENTRIFUGO_ADMIN_PASSWORD. Who reads the file must be sure
// that the value comes from the variable it refers to.
func checkEnvConflicts(settings map[string]any, knownEnvVars map[string]envconfig.VarInfo) error {
	var conflicts []string
	// envKeys are set variables which replace the value or what contains it.
	var walk func(path, envKey string, envKeys []string, value any)
	walk = func(path, envKey string, envKeys []string, value any) {
		// An item of an array may have the variable of the array.
		if _, ok := knownEnvVars[envKey]; ok && !slices.Contains(envKeys, envKey) && replacesValue(os.Getenv(envKey), value) {
			envKeys = append(slices.Clip(envKeys), envKey)
		}
		switch v := value.(type) {
		case string:
			if len(envKeys) > 0 && envVarReferenceRegex.MatchString(v) {
				conflicts = append(conflicts, fmt.Sprintf("option %q refers to an environment variable in the configuration file, "+
					"but is also set with %s: use only one of them", path, strings.Join(envKeys, ", ")))
			}
		case map[string]any:
			for key, item := range v {
				walk(appendKeyPath(path, key), envKey+"_"+strings.ToUpper(key), envKeys, item)
			}
		case []any:
			for i, item := range v {
				itemKey := envKey
				if name, ok := itemName(item); ok {
					itemKey += "_" + strings.ToUpper(configtypes.NameForEnv(name))
				}
				walk(appendKeyPath(path, fmt.Sprintf("[%d]", i)), itemKey, envKeys, item)
			}
		}
	}
	walk("", "CENTRIFUGO", nil, settings)
	if len(conflicts) == 0 {
		return nil
	}
	slices.Sort(conflicts)
	return fmt.Errorf("%s", strings.Join(conflicts, "; "))
}

// replacesValue reports whether a variable set to env replaces value of the
// file. An empty one does not, and a list of names adds objects to an array.
func replacesValue(env string, value any) bool {
	if items, ok := value.([]any); ok && len(items) > 0 {
		if _, named := itemName(items[0]); named {
			return strings.HasPrefix(env, "[")
		}
	}
	return env != ""
}

// itemName returns the name of an object in an array of named objects, such as
// proxies. It is a part of the names of variables for options of the object.
func itemName(item any) (string, bool) {
	m, ok := item.(map[string]any)
	if !ok {
		return "", false
	}
	name, ok := m["name"].(string)
	if !ok {
		return "", false
	}
	if expanded, err := configtypes.ExpandEnvVars(name, false); err == nil {
		name = expanded
	}
	return name, true
}

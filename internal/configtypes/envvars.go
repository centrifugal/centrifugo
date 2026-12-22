package configtypes

import (
	"fmt"
	"os"
	"reflect"
	"regexp"

	"github.com/go-viper/mapstructure/v2"
)

var (
	customEnvVarRegex     = regexp.MustCompile(`\$\{(CENTRIFUGO_VAR_[^}]+)}`)
	customEnvVarNameRegex = regexp.MustCompile(`^[A-Za-z0-9_]+`)
)

// envVarNotFoundError doesn't have what follows the name: in
// ${CENTRIFUGO_VAR_XXX:-value}, which is not supported, it may be a secret.
func envVarNotFoundError(name string) error {
	valid := customEnvVarNameRegex.FindString(name)
	if valid != name {
		return fmt.Errorf("environment variable not found: malformed reference to %q, must be ${%s}", valid, valid)
	}
	return fmt.Errorf("environment variable %q not found", name)
}

// ExpandFunc handles references to environment variables in s. An empty variable
// is an error unless allowEmpty.
type ExpandFunc func(s string, allowEmpty bool) (string, error)

// KeepEnvVars is an ExpandFunc which leaves references as they are.
func KeepEnvVars(s string, _ bool) (string, error) {
	return s, nil
}

// ExpandEnvVars is an ExpandFunc which replaces ${CENTRIFUGO_VAR_XXX} in s with
// values of environment variables. All of them must exist.
func ExpandEnvVars(s string, allowEmpty bool) (string, error) {
	for _, match := range customEnvVarRegex.FindAllStringSubmatch(s, -1) {
		value, ok := os.LookupEnv(match[1])
		if !ok {
			return "", envVarNotFoundError(match[1])
		}
		if value == "" && !allowEmpty {
			return "", fmt.Errorf("environment variable %q is empty", match[1])
		}
	}
	return customEnvVarRegex.ReplaceAllStringFunc(s, func(match string) string {
		return os.Getenv(customEnvVarRegex.FindStringSubmatch(match)[1])
	}), nil
}

func expandEnvVars(m map[string]string, expand ExpandFunc) error {
	for key, val := range m {
		expanded, err := expand(val, true)
		if err != nil {
			return err
		}
		m[key] = expanded
	}
	return nil
}

// expandedString is a string which was expanded already: what comes from an
// environment variable is never expanded again.
type expandedString string

// StringEnvVarsHookFunc expands ${CENTRIFUGO_VAR_XXX} in values of string
// options. An empty variable is an error: the option is a secret most likely,
// and an empty one may turn a check off. Options of other types are not
// expanded, errors about their values could show a secret.
func StringEnvVarsHookFunc(expand ExpandFunc) mapstructure.DecodeHookFunc {
	return func(f reflect.Type, t reflect.Type, data any) (any, error) {
		s, ok := data.(string)
		if !ok || t.Kind() != reflect.String {
			return data, nil
		}
		return expand(s, false)
	}
}

// ExpandedMapHookFunc keeps StringEnvVarsHookFunc from expanding a
// MapStringString again: its own hook did it, and the decoder looks at each key
// and value of the result. It must be the last hook.
func ExpandedMapHookFunc() mapstructure.DecodeHookFunc {
	return func(_ reflect.Type, _ reflect.Type, data any) (any, error) {
		m, ok := data.(MapStringString)
		if !ok {
			return data, nil
		}
		res := make(map[expandedString]expandedString, len(m))
		for key, val := range m {
			res[expandedString(key)] = expandedString(val)
		}
		return res, nil
	}
}

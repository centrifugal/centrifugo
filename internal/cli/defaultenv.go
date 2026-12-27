package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/centrifugal/centrifugo/v6/internal/config"
	"github.com/centrifugal/centrifugo/v6/internal/config/envconfig"
	"github.com/centrifugal/centrifugo/v6/internal/configtypes"

	"github.com/spf13/cobra"
)

func DefaultEnv() *cobra.Command {
	var baseConfigFile string
	var baseNonZeroOnly bool
	var defaultEnvCmd = &cobra.Command{
		Use:   "defaultenv",
		Short: "Generate full environment var list with defaults",
		Long:  `Generate full Centrifugo environment var list with defaults`,
		Run: func(cmd *cobra.Command, args []string) {
			defaultEnv(baseConfigFile, baseNonZeroOnly)
		},
	}
	defaultEnvCmd.Flags().StringVarP(&baseConfigFile, "base", "b", "", "path to the base config file to use")
	defaultEnvCmd.Flags().BoolVarP(&baseNonZeroOnly, "base-non-zero-only", "", false, "only output environment variables for values which were non zero in base config file")
	return defaultEnvCmd
}

func defaultEnv(baseFile string, baseNonZeroOnly bool) {
	_, meta, err := config.GetBaseConfig(baseFile)
	if err != nil {
		fmt.Printf("error: %v\n", err)
		os.Exit(1)
	}
	if err = validateBaseConfig(baseFile); err != nil {
		fmt.Printf("error: %v\n", err)
		os.Exit(1)
	}
	printSortedEnvVars(meta.KnownEnvVars, baseNonZeroOnly)
}

var namedArrayEnvVars = []string{
	"CENTRIFUGO_CHANNEL_NAMESPACES",
	"CENTRIFUGO_RPC_NAMESPACES",
	"CENTRIFUGO_CONSUMERS",
	"CENTRIFUGO_PROXIES",
}

func printSortedEnvVars(knownEnvVars map[string]envconfig.VarInfo, baseNonZeroOnly bool) {
	var envKeys []string
	for env := range knownEnvVars {
		envKeys = append(envKeys, env)
	}
	sort.Strings(envKeys)
	var out strings.Builder // Nothing is printed if there is an error.
	for _, env := range envKeys {
		if strings.HasSuffix(env, "-") {
			// Hacky way to skip unnecessary struct field, can be based on struct tag.
			continue
		}
		varInfo := knownEnvVars[env]
		if varInfo.Hidden {
			continue
		}
		if baseNonZeroOnly && !varInfo.NonZeroInFile {
			continue
		}
		value := valueToStringReflect(knownEnvVars[env].Field)
		if slices.Contains(namedArrayEnvVars, env) { // Special handling for named array env vars.
			var items []struct {
				Name string `json:"name"`
			}
			data, err := json.Marshal(varInfo.Field.Interface())
			if err != nil {
				fmt.Printf("error: %v\n", err)
				os.Exit(1)
			}
			if err = json.Unmarshal(data, &items); err != nil {
				fmt.Printf("error: %v\n", err)
				os.Exit(1)
			}
			names := make([]string, len(items))
			for i, item := range items {
				names[i] = item.Name
			}
			value = quoteEnvValue(strings.Join(names, envconfig.SliceSep), true)
		}
		if err := checkEnvValue(env, value); err != nil {
			// The output is usually redirected to a file.
			_, _ = fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		out.WriteString(env + "=" + value + "\n")
	}
	fmt.Print(out.String())
}

var (
	envValueEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\r", `\r`, `$`, `\$`, "`", "\\`")
	// escapedReferenceRegex matches ${CENTRIFUGO_VAR_XXX} after envValueEscaper.
	escapedReferenceRegex = regexp.MustCompile(`\\(\$\{CENTRIFUGO_VAR_[^}]+})`)
)

// quoteEnvValue quotes a value for a .env file, so that godotenv, which loads
// the file, gets the same value back. With keepReferences ${CENTRIFUGO_VAR_XXX}
// is not escaped: godotenv replaces it when the variable is set earlier in the
// file. godotenv.Marshal is not used since it changes values like "007" to 7.
// Backticks are escaped for those who load the file with a shell.
// See also checkEnvValue.
func quoteEnvValue(s string, keepReferences bool) string {
	s = envValueEscaper.Replace(s)
	if keepReferences {
		s = escapedReferenceRegex.ReplaceAllString(s, "$1")
	}
	return `"` + s + `"`
}

// checkEnvValue returns an error if a quoted value ends with a backslash or a
// double quote: godotenv does not parse it correctly, and may load another value
// without an error. The value may be a secret, so only the variable is named.
func checkEnvValue(env string, value string) error {
	unquoted, ok := strings.CutPrefix(value, `"`)
	if !ok {
		return nil
	}
	unquoted = strings.TrimSuffix(unquoted, `"`)
	if strings.HasSuffix(unquoted, `\`) || strings.HasSuffix(unquoted, `"`) {
		return fmt.Errorf("value of %s ends with a backslash or a double quote, this is not supported in .env files", env)
	}
	return nil
}

func jsonToEnvValue(v reflect.Value, keepReferences bool) string {
	jsonValue, err := json.Marshal(v.Interface())
	if err != nil {
		panic(err)
	}
	return quoteEnvValue(string(jsonValue), keepReferences)
}

// valueToStringReflect converts a reflect.Value to a string in a way suitable for environment variables.
func valueToStringReflect(v reflect.Value) string {
	switch v.Kind() {
	case reflect.Slice, reflect.Array:
		switch v.Type().Elem().Kind() {
		case reflect.Struct:
			// Centrifugo replaces references in StringKeyValues itself.
			_, isKeyValues := v.Interface().(configtypes.StringKeyValues)
			return jsonToEnvValue(v, !isKeyValues)
		case reflect.String:
			// A .env assignment takes one quoted value for the entire list.
			values := make([]string, v.Len())
			for i := range values {
				values[i] = v.Index(i).String()
			}
			return quoteEnvValue(strings.Join(values, envconfig.SliceSep), true)
		}
		elements := make([]string, v.Len())
		for i := range elements {
			elements[i] = valueToStringReflect(v.Index(i))
		}
		return `"` + strings.Join(elements, envconfig.SliceSep) + `"`
	case reflect.Struct:
		// You can customize how structs should be serialized if needed
		return fmt.Sprintf("%v", v.Interface()) // Fallback to default formatting (customize if necessary)
	case reflect.Map:
		// Centrifugo replaces references in maps itself.
		return jsonToEnvValue(v, false)
	case reflect.Pointer:
		if v.IsNil() {
			return ""
		}
		return valueToStringReflect(v.Elem()) // Dereference the pointer and recursively process
	case reflect.Invalid:
		return "" // Handle zero/nil values
	case reflect.String:
		return quoteEnvValue(v.String(), true)
	default:
		// Fallback for other types (int, bool, etc.)
		return fmt.Sprintf("%v", v.Interface())
	}
}

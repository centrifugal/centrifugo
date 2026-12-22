package config

import (
	"fmt"
	"regexp"
	"slices"
)

var (
	envVarReferenceRegex = regexp.MustCompile(`\$\{CENTRIFUGO_VAR_[^}]+}`)
	// Also $CENTRIFUGO_VAR_XXX, $(CENTRIFUGO_VAR_XXX) and a missing brace.
	notExpandedRegex = regexp.MustCompile(`\$\{\s*[A-Za-z_][A-Za-z0-9_.-]*\s*}|\$[{(]?\s*CENTRIFUGO`)
)

// notExpandedWarnings describes options of the configuration file with a
// reference to an environment variable which is not replaced, for example
// because of a typo in the prefix. A secret would then be the text of the
// reference, which everybody who sees the file knows. Only options are named:
// the text may be a part of a real secret.
func notExpandedWarnings(settings map[string]any) []string {
	var paths []string
	var walk func(path string, value any)
	walk = func(path string, value any) {
		switch v := value.(type) {
		case string:
			if notExpandedRegex.MatchString(envVarReferenceRegex.ReplaceAllString(v, "")) {
				paths = append(paths, path)
			}
		case map[string]any:
			for key, item := range v {
				walk(appendKeyPath(path, key), item)
			}
		case []any:
			for i, item := range v {
				walk(appendKeyPath(path, fmt.Sprintf("[%d]", i)), item)
			}
		}
	}
	walk("", settings)
	slices.Sort(paths)
	warnings := make([]string, 0, len(paths))
	for _, path := range slices.Compact(paths) {
		warnings = append(warnings, fmt.Sprintf("option %q looks like a reference to an environment variable, but it is not replaced: "+
			"only ${CENTRIFUGO_VAR_XXX} is supported", path))
	}
	return warnings
}

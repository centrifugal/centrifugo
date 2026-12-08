package tools

import (
	"os"
	"strings"
)

// GoDebugHas reports whether the GODEBUG environment variable contains
// setting, such as "http2xconnect=1".
func GoDebugHas(setting string) bool {
	for _, part := range strings.Split(os.Getenv("GODEBUG"), ",") {
		if strings.TrimSpace(part) == setting {
			return true
		}
	}
	return false
}

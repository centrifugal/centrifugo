package tools

import (
	"fmt"
	"os"
	"strings"

	"github.com/joho/godotenv"
)

// LoadDotEnv loads .env from the working directory when it exists. Variables
// already set are not overridden, so loading it twice changes nothing. It
// reports whether the file was loaded.
func LoadDotEnv() (bool, error) {
	if !FileExists(".env") {
		return false, nil
	}
	if err := godotenv.Load(); err != nil {
		data, readErr := os.ReadFile(".env")
		if readErr != nil {
			return false, readErr
		}
		// The error of godotenv is not returned: it has a part of the file, and
		// so may show secrets.
		return false, fmt.Errorf("malformed variable at line %d, check its name and quotes around the value",
			malformedDotEnvLine(string(data)))
	}
	return true, nil
}

// malformedDotEnvLine returns the line where the first malformed variable of a
// .env file starts. Everything before it can be parsed, and nothing which
// includes it can.
func malformedDotEnvLine(content string) int {
	lines := strings.SplitAfter(content, "\n")
	for n := len(lines) - 1; n > 0; n-- {
		if _, err := godotenv.Unmarshal(strings.Join(lines[:n], "")); err == nil {
			return n + 1
		}
	}
	return 1
}

package tools

import "github.com/joho/godotenv"

// LoadDotEnv loads .env from the working directory when it exists. Variables
// already set are not overridden, so loading it twice changes nothing. It
// reports whether the file was loaded.
func LoadDotEnv() (bool, error) {
	if !FileExists(".env") {
		return false, nil
	}
	if err := godotenv.Load(); err != nil {
		return false, err
	}
	return true, nil
}

package tools

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
)

// StripPassword from URL address.
func StripPassword(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return address
	}
	// Use url.Redacted, which replaces the password in the parsed userinfo before
	// re-encoding. The previous approach string-replaced the DECODED password in
	// the ENCODED URL, so a password containing a URL-special char (e.g. "@", a
	// space, or non-ASCII) never matched and was logged in the clear.
	return u.Redacted()
}

// GetLogAddresses returns a string with addresses (concatenated with comma)
// with password stripped from each address.
func GetLogAddresses(addresses []string) string {
	cleanedAddresses := make([]string, 0, len(addresses))
	for _, a := range addresses {
		cleanedAddress := StripPassword(a)
		cleanedAddresses = append(cleanedAddresses, cleanedAddress)
	}
	return strings.Join(cleanedAddresses, ", ")
}

// RedactedLogURLs prepares URLs to be logged or shown in UI stripping auth info from them.
func RedactedLogURLs(urls ...string) []string {
	var result []string

	for _, input := range urls {
		// Split the input by commas to handle comma-separated URLs.
		urlParts := strings.Split(input, ",")
		var cleanedParts []string

		for _, urlString := range urlParts {
			parsedURL, err := url.Parse(strings.TrimSpace(urlString))
			var cleanedURL string
			if err != nil {
				cleanedURL = "<invalid_url>"
			} else {
				cleanedURL = parsedURL.Redacted()
			}
			cleanedParts = append(cleanedParts, cleanedURL)
		}

		// Combine the cleaned URLs back into a comma-separated string.
		if len(cleanedParts) > 0 {
			result = append(result, strings.Join(cleanedParts, ","))
		}
	}

	return result
}

// ErrInvalidURL is returned by HideURL. The usual reason is a password put into
// a URL as it is.
var ErrInvalidURL = errors.New("not a valid URL: special characters in user name and password must be percent-encoded")

// HideURL returns err, or ErrInvalidURL if err is about parsing a URL: such an
// error has the URL with its password.
func HideURL(err error) error {
	if urlErr := (*url.Error)(nil); errors.As(err, &urlErr) {
		return ErrInvalidURL
	}
	return err
}

var plainAddressRegex = regexp.MustCompile(`^([a-z+]+://)?([A-Za-z0-9._-]+|\[[0-9A-Fa-f:.%]+])?(:[0-9]*)?/?$`)

// HideCredentials prepares comma-separated addresses, URLs or not, to be shown.
// Everything before the last "@" of an address is removed: it may be a token in
// place of a user name, or a password which is not encoded, so that the address
// can't be parsed correctly. What is not a plain address then is not shown.
func HideCredentials(addresses string) string {
	parts := strings.Split(addresses, ",")
	for i, part := range parts {
		prefix, address := "", strings.TrimSpace(part)
		if at := strings.LastIndex(address, "@"); at >= 0 {
			prefix, address = "***@", address[at+1:]
		}
		if !plainAddressRegex.MatchString(address) {
			prefix, address = "", "<invalid_address>"
		}
		parts[i] = prefix + address
	}
	return strings.Join(parts, ",")
}

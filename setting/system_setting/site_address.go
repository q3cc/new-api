package system_setting

import (
	"net"
	"net/url"
	"strings"
	"unicode"

	"github.com/QuantumNous/new-api/common"
)

// SiteAlternateAddresses lists the other public addresses of this site, one
// per line or comma separated, such as a backup domain for users who cannot
// open ServerAddress.
var SiteAlternateAddresses = ""

// SplitSiteAddresses splits a SiteAlternateAddresses value into addresses
// without trailing slashes.
func SplitSiteAddresses(raw string) []string {
	fields := strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
	addresses := make([]string, 0, len(fields))
	for _, field := range fields {
		addresses = append(addresses, strings.TrimRight(field, "/"))
	}
	return addresses
}

// ParseSiteAddress accepts an absolute HTTP(S) URL with a host and no
// credentials, query or fragment, so a link can be built by appending a path.
func ParseSiteAddress(address string) (*url.URL, bool) {
	parsed, err := url.Parse(address)
	if err != nil || strings.Contains(address, "#") {
		return nil, false
	}
	if !strings.EqualFold(parsed.Scheme, "http") && !strings.EqualFold(parsed.Scheme, "https") {
		return nil, false
	}
	if parsed.Host == "" || parsed.Hostname() == "" || parsed.User != nil || parsed.Opaque != "" || parsed.RawQuery != "" || parsed.ForceQuery {
		return nil, false
	}
	return parsed, true
}

// ResolveSiteAddress returns the configured address whose host is the one a
// request was sent to, so a link mailed to a user opens the site they used.
// The request host only selects among configured addresses and never ends up
// in a link itself: an unlisted or missing host gets ServerAddress.
func ResolveSiteAddress(requestHost string) string {
	common.OptionMapRWMutex.RLock()
	serverAddress, alternates := ServerAddress, SiteAlternateAddresses
	common.OptionMapRWMutex.RUnlock()
	serverAddress = strings.TrimRight(serverAddress, "/")
	if strings.TrimSpace(requestHost) == "" {
		return serverAddress
	}
	for _, address := range SplitSiteAddresses(alternates) {
		parsed, ok := ParseSiteAddress(address)
		if ok && siteHostKey(parsed.Scheme, parsed.Host) == siteHostKey(parsed.Scheme, requestHost) {
			return address
		}
	}
	return serverAddress
}

// siteHostKey compares hosts without case, a trailing dot or the scheme's
// default port.
func siteHostKey(scheme, host string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	hostname, port, err := net.SplitHostPort(host)
	if err != nil {
		return strings.TrimSuffix(host, ".")
	}
	if (strings.EqualFold(scheme, "http") && port == "80") || (strings.EqualFold(scheme, "https") && port == "443") {
		return strings.TrimSuffix(strings.TrimSuffix(host, ":"+port), ".")
	}
	return net.JoinHostPort(strings.TrimSuffix(hostname, "."), port)
}

package sub

import (
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
)

// https://www.cloudflare.com/ips-v4/ and /ips-v6/ . Used for display only.
var cfEdges = func() []netip.Prefix {
	var prefixes []netip.Prefix
	for _, s := range strings.Fields(`173.245.48.0/20 103.21.244.0/22 103.22.200.0/22 103.31.4.0/22
 141.101.64.0/18 108.162.192.0/18 190.93.240.0/20 188.114.96.0/20 197.234.240.0/22
 198.41.128.0/17 162.158.0.0/15 104.16.0.0/13 104.24.0.0/14 172.64.0.0/13 131.0.72.0/22
 2400:cb00::/32 2606:4700::/32 2803:f800::/32 2405:b500::/32 2405:8100::/32 2a06:98c0::/29 2c0f:f248::/32`) {
		prefixes = append(prefixes, netip.MustParsePrefix(s))
	}
	return prefixes
}()

func subscriptionIP(r *http.Request) (string, bool) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return "", false
	}
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return "", false
	}
	peer = peer.Unmap().WithZone("")
	for _, edge := range cfEdges {
		if !edge.Contains(peer) {
			continue
		}
		values := r.Header.Values("CF-Connecting-IP")
		if len(values) == 1 {
			a, err := netip.ParseAddr(strings.TrimSpace(values[0]))
			a = a.Unmap()
			if err == nil && a.Zone() == "" && a.IsGlobalUnicast() && !a.IsPrivate() {
				return a.String(), true
			}
		}
		break
	}
	return peer.String(), false
}

var osPatterns = []struct {
	name string
	re   *regexp.Regexp
}{
	{"iPadOS", regexp.MustCompile(`(?i)\biPadOS[ /]([0-9]{1,3}(?:[._][0-9]{1,3}){0,3})\b`)},
	{"iOS", regexp.MustCompile(`(?i)\b(?:iPhone OS|CPU OS|iOS)[ /]([0-9]{1,3}(?:[._][0-9]{1,3}){0,3})\b`)},
	{"Android", regexp.MustCompile(`(?i)\bAndroid[ /]([0-9]{1,3}(?:\.[0-9]{1,3}){0,3})\b`)},
	{"macOS", regexp.MustCompile(`(?i)\b(?:Mac OS X|macOS)[ /]([0-9]{1,3}(?:[._][0-9]{1,3}){0,3})\b`)},
	{"Windows NT", regexp.MustCompile(`(?i)\bWindows NT ([0-9]{1,3}(?:\.[0-9]{1,3}){0,3})\b`)},
}
var bareOS = regexp.MustCompile(`(?i)\b(iPhone|iPad|iOS|iPadOS|Android|Windows|macOS|Macintosh|Linux)\b`)

func accessOS(ua string) string {
	if len(ua) > 512 {
		ua = ua[:512]
	}
	for _, p := range osPatterns {
		if m := p.re.FindStringSubmatch(ua); m != nil {
			return p.name + " " + strings.ReplaceAll(m[1], "_", ".")
		}
	}
	switch strings.ToLower(bareOS.FindString(ua)) {
	case "iphone", "ios":
		return "iOS"
	case "ipad", "ipados":
		return "iPadOS"
	case "android":
		return "Android"
	case "windows":
		return "Windows"
	case "macintosh", "macos":
		return "macOS"
	case "linux":
		return "Linux"
	}
	return ""
}

func cfCountry(r *http.Request, viaCF bool) string {
	values := r.Header.Values("CF-IPCountry")
	if !viaCF || len(values) != 1 {
		return ""
	}
	s := strings.ToUpper(strings.TrimSpace(values[0]))
	if len(s) != 2 || s == "XX" || s[0] < 'A' || s[0] > 'Z' || s[1] < 'A' || s[1] > 'Z' {
		return ""
	}
	return s
}

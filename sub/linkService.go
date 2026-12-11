package sub

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/CatMsg/NovaPanel/logger"
	"github.com/CatMsg/NovaPanel/util"
)

type Link struct {
	Type   string `json:"type"`
	Remark string `json:"remark"`
	Uri    string `json:"uri"`
}

type LinkService struct {
}

var errUpstreamSubscription = errors.New("upstream subscription unavailable")

func (s *LinkService) GetLinks(linkJson *json.RawMessage, types string, clientInfo string) []string {
	result, _ := s.GetLinksContext(context.Background(), linkJson, types, clientInfo)
	return result
}

func (s *LinkService) GetLinksContext(ctx context.Context, linkJson *json.RawMessage, types string, clientInfo string) ([]string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	links := []Link{}
	var result []string
	if linkJson == nil || len(strings.TrimSpace(string(*linkJson))) == 0 {
		return result, nil
	}
	if err := json.Unmarshal(*linkJson, &links); err != nil {
		return nil, fmt.Errorf("decode subscription links: %w", err)
	}
	for _, link := range links {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		switch link.Type {
		case "external":
			result = append(result, link.Uri)
		case "sub":
			subLinks, _, err := util.FetchExternalLinkWithHeadersContext(ctx, link.Uri, 15*time.Second)
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if err != nil {
				return nil, fmt.Errorf("%w: %w", errUpstreamSubscription, err)
			}
			if strings.TrimSpace(subLinks) == "" {
				return nil, fmt.Errorf("%w: empty source response", errUpstreamSubscription)
			}
			result = append(result, strings.Split(subLinks, "\n")...)
		case "local":
			if types == "all" {
				result = append(result, s.addClientInfo(normalizeLegacyIPv6Link(link.Uri), clientInfo))
			}
		}
	}
	return result, nil
}

func normalizeLegacyIPv6Link(uri string) string {
	if strings.HasPrefix(uri, "http2://") || strings.HasPrefix(uri, "http3://") {
		return normalizeLegacyNaiveIPv6(uri)
	}
	link, err := url.Parse(uri)
	if err != nil || strings.HasPrefix(link.Host, "[") {
		return uri
	}
	switch link.Scheme {
	case "socks5", "ss", "hysteria", "hysteria2", "anytls", "tuic", "vless", "trojan":
	default:
		return uri
	}
	index := strings.LastIndexByte(link.Host, ':')
	if index < 0 {
		return uri
	}
	host, port := link.Host[:index], link.Host[index+1:]
	ip, err := netip.ParseAddr(host)
	if err != nil || !ip.Is6() {
		return uri
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return uri
	}
	link.Host = net.JoinHostPort(host, port)
	return link.String()
}

func normalizeLegacyNaiveIPv6(uri string) string {
	prefix := "http2://"
	if strings.HasPrefix(uri, "http3://") {
		prefix = "http3://"
	}
	rest := strings.TrimPrefix(uri, prefix)
	encoded, suffix := rest, ""
	if i := strings.IndexAny(rest, "?#"); i >= 0 {
		encoded, suffix = rest[:i], rest[i:]
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return uri
	}
	separator := strings.LastIndexByte(string(decoded), '@')
	if separator < 0 {
		return uri
	}
	credentials, hostPort := string(decoded[:separator]), string(decoded[separator+1:])
	if strings.HasPrefix(hostPort, "[") {
		return uri
	}
	index := strings.LastIndexByte(hostPort, ':')
	if index < 0 {
		return uri
	}
	host, port := hostPort[:index], hostPort[index+1:]
	ip, err := netip.ParseAddr(host)
	if err != nil || !ip.Is6() {
		return uri
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return uri
	}
	return prefix + base64.StdEncoding.EncodeToString([]byte(credentials+"@"+net.JoinHostPort(host, port))) + suffix
}

func (s *LinkService) addClientInfo(uri string, clientInfo string) string {
	protocol := strings.Split(uri, "://")
	if len(protocol) < 2 {
		return uri
	}
	if len(clientInfo) == 0 && protocol[0] != "mierus" {
		return uri
	}
	switch protocol[0] {
	case "vmess":
		var vmessJson map[string]interface{}
		config, err := util.B64StrToByte(protocol[1])
		if err != nil {
			logger.Warning("sub: Error decoding vmess content:", err)
			return uri
		}
		err = json.Unmarshal(config, &vmessJson)
		if err != nil {
			logger.Warning("sub: Error decoding vmess content:", err)
			return uri
		}
		remark, _ := vmessJson["ps"].(string)
		vmessJson["ps"] = remark + clientInfo
		result, err := json.MarshalIndent(vmessJson, "", "  ")
		if err != nil {
			logger.Warning("sub: Error decoding vmess + clientInfo content:", err)
			return uri
		}
		return "vmess://" + util.ByteToB64Str(result)
	case "mierus":
		parsed, err := url.Parse(uri)
		if err != nil {
			logger.Warning("sub: Error parsing Mieru link:", err)
			return uri
		}
		query := parsed.Query()
		profile := query.Get("profile")
		if profile != "" {
			query.Set("profile", profile+clientInfo)
			parsed.RawQuery = util.EncodeMieruQuery(query)
		} else {
			parsed.Fragment += clientInfo
		}
		return parsed.String()
	default:
		return uri + clientInfo
	}
}

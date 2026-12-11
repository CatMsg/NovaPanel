package util

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/CatMsg/NovaPanel/database/model"
	"github.com/CatMsg/NovaPanel/util/common"
)

var InboundTypeWithLink = []string{"socks", "http", "mixed", "shadowsocks", "naive", "hysteria", "hysteria2", "anytls", "tuic", "vless", "trojan", "vmess", "mieru", "masque"}

type LinkParam struct {
	Key   string
	Value string
}

func LinkGenerator(clientConfig json.RawMessage, i *model.Inbound, hostname string) []string {
	if i == nil {
		return nil
	}
	inbound, err := i.MarshalFull()
	if err != nil {
		return []string{}
	}

	var tls map[string]interface{}
	if i.TlsId > 0 {
		tls = prepareTls(i.Tls)
		if i.Type == "tuic" {
			tls = ensureTuicALPN(tls)
		}
	}

	var userConfig map[string]map[string]interface{}
	if err := json.Unmarshal(clientConfig, &userConfig); err != nil {
		return []string{}
	}

	var Addrs []map[string]interface{}
	if err := json.Unmarshal(i.Addrs, &Addrs); err != nil {
		return []string{}
	}
	if len(Addrs) == 0 {
		Addrs = append(Addrs, map[string]interface{}{
			"server":      hostname,
			"server_port": (*inbound)["listen_port"],
			"remark":      i.Tag,
		})
		if i.TlsId > 0 {
			Addrs[0]["tls"] = tls
		}
	} else {
		validAddrs := make([]map[string]interface{}, 0, len(Addrs))
		for _, addr := range Addrs {
			if addr == nil {
				continue
			}
			addrRemark, _ := addr["remark"].(string)
			addr["remark"] = i.Tag + addrRemark
			if i.TlsId > 0 {
				newTls := map[string]interface{}{}
				for k, v := range tls {
					newTls[k] = v
				}

				// Override tls
				if addrTls, ok := addr["tls"].(map[string]interface{}); ok {
					for k, v := range addrTls {
						newTls[k] = v
					}
				}
				if i.Type == "tuic" {
					newTls = ensureTuicALPN(newTls)
				}
				addr["tls"] = newTls
			}
			validAddrs = append(validAddrs, addr)
		}
		Addrs = validAddrs
	}
	validAddrs := make([]map[string]interface{}, 0, len(Addrs))
	for _, addr := range Addrs {
		host, ok := addr["server"].(string)
		if !ok || strings.TrimSpace(host) == "" {
			continue
		}
		port, ok := integerValue(addr["server_port"])
		if !ok || port < 1 || port > 65535 {
			continue
		}
		validAddrs = append(validAddrs, addr)
	}
	Addrs = validAddrs

	switch i.Type {
	case "socks":
		return socksLink(userConfig["socks"], Addrs)
	case "http":
		compatible, err := HTTPInboundURICompatible(clientConfig, i)
		if err != nil || !compatible {
			return []string{}
		}
		return httpLink(userConfig["http"], Addrs)
	case "mixed":
		return append(
			socksLink(userConfig["socks"], Addrs),
			httpLink(userConfig["http"], Addrs)...,
		)
	case "shadowsocks":
		return shadowsocksLink(userConfig, *inbound, Addrs)
	case "naive":
		return naiveLink(userConfig["naive"], *inbound, Addrs)
	case "hysteria":
		return hysteriaLink(userConfig["hysteria"], *inbound, Addrs)
	case "hysteria2":
		return hysteria2Link(userConfig["hysteria2"], *inbound, Addrs)
	case "tuic":
		return tuicLink(userConfig["tuic"], *inbound, Addrs)
	case "vless":
		return vlessLink(userConfig["vless"], *inbound, Addrs, boolValue(tls["enabled"]))
	case "anytls":
		return anytlsLink(userConfig["anytls"], Addrs)
	case "trojan":
		return trojanLink(userConfig["trojan"], *inbound, Addrs)
	case "vmess":
		return vmessLink(userConfig["vmess"], *inbound, Addrs)
	case "mieru":
		return mieruLink(userConfig["mieru"], *inbound, Addrs)
	}

	return []string{}
}

func mieruLink(
	userConfig map[string]interface{},
	inbound map[string]interface{},
	addrs []map[string]interface{}) []string {
	username, _ := userConfig["name"].(string)
	password, _ := userConfig["password"].(string)
	if strings.TrimSpace(username) == "" || strings.TrimSpace(password) == "" {
		return nil
	}
	transport, _ := inbound["transport"].(string)
	transport = strings.ToUpper(strings.TrimSpace(transport))
	if transport == "" {
		transport = "TCP"
	}
	multiplexing, _ := inbound["multiplexing"].(string)
	handshakeMode, _ := inbound["handshake_mode"].(string)
	trafficPattern, _ := inbound["traffic_pattern"].(string)

	links := make([]string, 0, len(addrs))
	for _, addr := range addrs {
		server, _ := addr["server"].(string)
		if strings.TrimSpace(server) == "" {
			continue
		}
		query := url.Values{}
		remark, _ := addr["remark"].(string)
		if remark == "" {
			remark, _ = inbound["tag"].(string)
		}
		query.Set("profile", remark)
		query.Add("port", fmt.Sprintf("%.0f", numberAsFloat64(addr["server_port"])))
		query.Add("protocol", transport)
		if mtu := int(numberAsFloat64(inbound["mtu"])); mtu > 0 {
			query.Set("mtu", fmt.Sprint(mtu))
		}
		if multiplexing != "" {
			query.Set("multiplexing", strings.ToUpper(multiplexing))
		}
		if handshakeMode != "" {
			query.Set("handshake-mode", strings.ToUpper(handshakeMode))
		}
		switch strings.ToUpper(strings.TrimSpace(trafficPattern)) {
		case "BALANCED":
			query.Set("traffic-pattern", "CIcIEAAaBAgAEAAiCAgCEAAYBCAGKgQIIBBA")
		case "ENHANCED":
			query.Set("traffic-pattern", "CIUQEAEaBAgBEAUiCAgBEAEYBiAIKgUIQBCAAQ==")
		}
		link := &url.URL{
			Scheme:   "mierus",
			User:     url.UserPassword(username, password),
			Host:     server,
			RawQuery: EncodeMieruQuery(query),
		}
		links = append(links, link.String())
	}
	return links
}

// EncodeMieruQuery uses percent-encoded spaces for clients that don't decode
// application/x-www-form-urlencoded '+' characters in Mieru profile names.
func EncodeMieruQuery(query url.Values) string {
	return strings.ReplaceAll(query.Encode(), "+", "%20")
}

func numberAsFloat64(value interface{}) float64 {
	switch typed := value.(type) {
	case float64:
		return typed
	case int:
		return float64(typed)
	case int64:
		return float64(typed)
	case uint:
		return float64(typed)
	case json.Number:
		result, _ := typed.Float64()
		return result
	default:
		result, _ := strconv.ParseFloat(fmt.Sprint(value), 64)
		return result
	}
}

func prepareTls(t *model.Tls) map[string]interface{} {
	var iTls, oTls map[string]interface{}
	if err := json.Unmarshal(t.Client, &oTls); err != nil {
		return nil
	}
	if err := json.Unmarshal(t.Server, &iTls); err != nil {
		return nil
	}

	for k, v := range iTls {
		switch k {
		case "enabled", "server_name", "alpn":
			oTls[k] = v
		case "reality":
			reality := v.(map[string]interface{})
			clientReality := oTls["reality"].(map[string]interface{})
			clientReality["enabled"] = reality["enabled"]
			if shortIDs, hasSIds := reality["short_id"].([]interface{}); hasSIds && len(shortIDs) > 0 {
				clientReality["short_id"] = shortIDs[common.RandomInt(len(shortIDs))]
			}
			oTls["reality"] = clientReality
		}
	}
	return oTls
}

func ensureTuicALPN(tls map[string]interface{}) map[string]interface{} {
	if tls == nil {
		return nil
	}

	raw, ok := tls["alpn"]
	if !ok || raw == nil {
		tls["alpn"] = []string{"h3"}
	}
	return tls
}

func linkHostPort(addr map[string]interface{}) string {
	host, _ := addr["server"].(string)
	host = strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
	return net.JoinHostPort(host, strconv.FormatFloat(numberAsFloat64(addr["server_port"]), 'f', 0, 64))
}

func socksLink(userConfig map[string]interface{}, addrs []map[string]interface{}) []string {
	var links []string
	for _, addr := range addrs {
		username, _ := userConfig["username"].(string)
		password, _ := userConfig["password"].(string)
		links = append(links, "socks5://"+url.UserPassword(username, password).String()+"@"+linkHostPort(addr))
	}
	return links
}

func httpLink(userConfig map[string]interface{}, addrs []map[string]interface{}) []string {
	if userConfig == nil {
		return nil
	}
	username, _ := userConfig["username"].(string)
	password, _ := userConfig["password"].(string)
	var links []string
	for _, addr := range addrs {
		server, ok := addr["server"].(string)
		if !ok || strings.TrimSpace(server) == "" {
			continue
		}
		port, ok := integerValue(addr["server_port"])
		if !ok || port < 1 || port > 65535 {
			continue
		}
		scheme := "http"
		if tls, ok := addr["tls"].(map[string]interface{}); ok && boolValue(tls["enabled"]) {
			scheme = "https"
		}
		server = strings.TrimPrefix(strings.TrimSuffix(server, "]"), "[")
		link := url.URL{
			Scheme:   scheme,
			User:     url.UserPassword(username, password),
			Host:     net.JoinHostPort(server, strconv.Itoa(port)),
			Fragment: fmt.Sprint(addr["remark"]),
		}
		links = append(links, link.String())
	}
	return links
}

func shadowsocksLink(
	userConfig map[string]map[string]interface{},
	inbound map[string]interface{},
	addrs []map[string]interface{}) []string {

	var userPass []string
	method, _ := inbound["method"].(string)
	if strings.HasPrefix(method, "2022") {
		inbPass, _ := inbound["password"].(string)
		userPass = append(userPass, inbPass)
	}
	var pass string
	if method == "2022-blake3-aes-128-gcm" {
		pass, _ = userConfig["shadowsocks16"]["password"].(string)
	} else {
		pass, _ = userConfig["shadowsocks"]["password"].(string)
	}
	userPass = append(userPass, pass)

	uriBase := fmt.Sprintf("ss://%s", toBase64([]byte(fmt.Sprintf("%s:%s", method, strings.Join(userPass, ":")))))

	var links []string
	for _, addr := range addrs {
		links = append(links, fmt.Sprintf("%s@%s#%s", uriBase, linkHostPort(addr), addr["remark"].(string)))
	}
	return links
}

func naiveLink(
	userConfig map[string]interface{},
	inbound map[string]interface{},
	addrs []map[string]interface{}) []string {

	password, _ := userConfig["password"].(string)
	username, _ := userConfig["username"].(string)

	baseUri := naiveBaseUri(userConfig, inbound)
	var links []string

	for _, addr := range addrs {
		var params []LinkParam
		params = append(params, LinkParam{"padding", "1"})
		if tls, ok := addr["tls"].(map[string]interface{}); ok {
			if sni, ok := tls["server_name"].(string); ok {
				params = append(params, LinkParam{"peer", sni})
			}
			if alpn, ok := tls["alpn"].([]interface{}); ok {
				alpnList := make([]string, len(alpn))
				for i, v := range alpn {
					alpnList[i] = v.(string)
				}
				params = append(params, LinkParam{"alpn", strings.Join(alpnList, ",")})
			}
			if insecure, ok := tls["insecure"].(bool); ok && insecure {
				params = append(params, LinkParam{"insecure", "1"})
			}
		}
		if tfo, ok := inbound["tcp_fast_open"].(bool); ok && tfo {
			params = append(params, LinkParam{"tfo", "1"})
		} else {
			params = append(params, LinkParam{"tfo", "0"})
		}

		uri := baseUri + toBase64([]byte(fmt.Sprintf("%s:%s@%s", username, password, linkHostPort(addr))))
		links = append(links, addParams(uri, params, addr["remark"].(string)))
	}
	return links
}

func naiveBaseUri(userConfig, inbound map[string]interface{}) string {
	var outbound map[string]interface{}
	if raw, ok := inbound["out_json"].(json.RawMessage); ok {
		_ = json.Unmarshal(raw, &outbound)
	}
	if outbound == nil {
		outbound, _ = inbound["out_json"].(map[string]interface{})
	}
	if quic, ok := userConfig["quic"].(bool); ok {
		outbound = map[string]interface{}{"quic": quic}
	}
	if NaiveUsesQUIC(inbound, outbound) {
		return "http3://"
	}
	return "http2://"
}

// NaiveLinkScheme returns the protocol for an existing managed share link.
func NaiveLinkScheme(inbound, userConfig map[string]interface{}) string {
	return strings.TrimSuffix(naiveBaseUri(userConfig, inbound), "://")
}

func hysteriaLink(
	userConfig map[string]interface{},
	inbound map[string]interface{},
	addrs []map[string]interface{}) []string {

	baseUri := "hysteria://"
	var links []string

	for _, addr := range addrs {
		var params []LinkParam
		if upmbps, ok := inbound["up_mbps"].(float64); ok {
			params = append(params, LinkParam{"downmbps", fmt.Sprintf("%.0f", upmbps)})
		}
		if downmbps, ok := inbound["down_mbps"].(float64); ok {
			params = append(params, LinkParam{"upmbps", fmt.Sprintf("%.0f", downmbps)})
		}
		if auth, ok := userConfig["auth_str"].(string); ok {
			params = append(params, LinkParam{"auth", auth})
		}
		if tls, ok := addr["tls"].(map[string]interface{}); ok {
			getTlsParams(&params, tls, "insecure")
		}
		if obfs, ok := inbound["obfs"].(string); ok {
			params = append(params, LinkParam{"obfs", obfs})
		}
		if tfo, ok := inbound["tcp_fast_open"].(bool); ok && tfo {
			params = append(params, LinkParam{"fastopen", "1"})
		} else {
			params = append(params, LinkParam{"fastopen", "0"})
		}
		var outJson map[string]interface{}
		raw, ok := inbound["out_json"].(json.RawMessage)
		if !ok || json.Unmarshal(raw, &outJson) != nil {
			return []string{} // Handle error
		}
		if mport, ok := outJson["server_ports"].([]interface{}); ok {
			mportList := make([]string, len(mport))
			for i, v := range mport {
				port, ok := v.(string)
				if !ok {
					return []string{}
				}
				mportList[i] = port
			}
			params = append(params, LinkParam{"mport", strings.Join(mportList, ",")})
		}

		uri := baseUri + linkHostPort(addr)
		links = append(links, addParams(uri, params, addr["remark"].(string)))
	}

	return links
}

func hysteria2Link(
	userConfig map[string]interface{},
	inbound map[string]interface{},
	addrs []map[string]interface{}) []string {

	password, _ := userConfig["password"].(string)
	baseUri := "hysteria2://" + url.User(password).String() + "@"
	var links []string

	for _, addr := range addrs {
		var params []LinkParam
		if upmbps, ok := inbound["up_mbps"].(float64); ok {
			params = append(params, LinkParam{"downmbps", fmt.Sprintf("%.0f", upmbps)})
		}
		if downmbps, ok := inbound["down_mbps"].(float64); ok {
			params = append(params, LinkParam{"upmbps", fmt.Sprintf("%.0f", downmbps)})
		}
		if tls, ok := addr["tls"].(map[string]interface{}); ok {
			getTlsParams(&params, tls, "insecure")
		}
		if obfs, ok := inbound["obfs"].(map[string]interface{}); ok {
			if obfsType, ok := obfs["type"].(string); ok {
				params = append(params, LinkParam{"obfs", obfsType})
			}
			if obfsPassword, ok := obfs["password"].(string); ok {
				params = append(params, LinkParam{"obfs-password", obfsPassword})
			}
		}
		if tfo, ok := inbound["tcp_fast_open"].(bool); ok && tfo {
			params = append(params, LinkParam{"fastopen", "1"})
		} else {
			params = append(params, LinkParam{"fastopen", "0"})
		}
		var outJson map[string]interface{}
		raw, ok := inbound["out_json"].(json.RawMessage)
		if !ok || json.Unmarshal(raw, &outJson) != nil {
			return []string{} // Handle error
		}
		if mport, ok := outJson["server_ports"].([]interface{}); ok {
			mportList := make([]string, len(mport))
			for i, v := range mport {
				port, ok := v.(string)
				if !ok {
					return []string{}
				}
				mportList[i] = port
			}
			params = append(params, LinkParam{"mport", strings.Join(mportList, ",")})
		}

		uri := baseUri + linkHostPort(addr)
		links = append(links, addParams(uri, params, addr["remark"].(string)))
	}

	return links
}

func anytlsLink(
	userConfig map[string]interface{},
	addrs []map[string]interface{}) []string {

	password, _ := userConfig["password"].(string)
	baseUri := "anytls://" + url.User(password).String() + "@"
	var links []string

	for _, addr := range addrs {
		var params []LinkParam
		if tls, ok := addr["tls"].(map[string]interface{}); ok {
			getTlsParams(&params, tls, "insecure")
		}

		uri := baseUri + linkHostPort(addr)
		links = append(links, addParams(uri, params, addr["remark"].(string)))
	}

	return links
}

func tuicLink(
	userConfig map[string]interface{},
	inbound map[string]interface{},
	addrs []map[string]interface{}) []string {

	password, _ := userConfig["password"].(string)
	uuid, _ := userConfig["uuid"].(string)
	baseUri := "tuic://" + url.UserPassword(uuid, password).String() + "@"
	var links []string

	for _, addr := range addrs {
		var params []LinkParam
		if tls, ok := addr["tls"].(map[string]interface{}); ok {
			getTlsParams(&params, tls, "insecure")
		}
		if congestionControl, ok := inbound["congestion_control"].(string); ok {
			params = append(params, LinkParam{"congestion_control", congestionControl})
		}

		uri := baseUri + linkHostPort(addr)
		links = append(links, addParams(uri, params, addr["remark"].(string)))
	}

	return links
}

func vlessLink(
	userConfig map[string]interface{},
	inbound map[string]interface{},
	addrs []map[string]interface{},
	serverTLSEnabled bool) []string {

	uuid, _ := userConfig["uuid"].(string)
	baseParams := getTransportParams(inbound["transport"])
	baseParams = append(baseParams, vlessWebSocketEarlyDataParams(inbound["transport"])...)
	var links []string

	for _, addr := range addrs {
		params := make([]LinkParam, len(baseParams))
		copy(params, baseParams)
		if tls, ok := addr["tls"].(map[string]interface{}); ok && boolValue(tls["enabled"]) {
			getTlsParams(&params, tls, "allowInsecure")
			if flow := EffectiveVLESSFlow(inbound, serverTLSEnabled); flow != "" {
				params = append(params, LinkParam{"flow", flow})
			}
		}
		uri := fmt.Sprintf("vless://%s@%s", uuid, linkHostPort(addr))
		uri = addParams(uri, params, addr["remark"].(string))
		links = append(links, uri)
	}

	return links
}

func vlessWebSocketEarlyDataParams(transportValue interface{}) []LinkParam {
	transport, ok := transportValue.(map[string]interface{})
	if !ok || transport["type"] != "ws" {
		return nil
	}
	var params []LinkParam
	maxEarlyData, headerName := WebSocketEarlyData(transport)
	if maxEarlyData > 0 {
		params = append(params, LinkParam{"ed", strconv.Itoa(maxEarlyData)})
	}
	if headerName != "" {
		params = append(params, LinkParam{"eh", headerName})
	}
	return params
}

func trojanLink(
	userConfig map[string]interface{},
	inbound map[string]interface{},
	addrs []map[string]interface{}) []string {
	password, _ := userConfig["password"].(string)
	baseParams := getTransportParams(inbound["transport"])
	var links []string

	for _, addr := range addrs {
		params := make([]LinkParam, len(baseParams))
		copy(params, baseParams)
		if tls, ok := addr["tls"].(map[string]interface{}); ok && boolValue(tls["enabled"]) {
			getTlsParams(&params, tls, "allowInsecure")
		}
		uri := "trojan://" + url.User(password).String() + "@" + linkHostPort(addr)
		uri = addParams(uri, params, addr["remark"].(string))
		links = append(links, uri)
	}

	return links
}

func vmessLink(
	userConfig map[string]interface{},
	inbound map[string]interface{},
	addrs []map[string]interface{}) []string {

	uuid, _ := userConfig["uuid"].(string)
	transportParams := getTransportParams(inbound["transport"])
	var links []string

	baseParams := map[string]interface{}{
		"v":   "2",
		"id":  uuid,
		"aid": 0,
	}

	var net, typ, host, path string
	for _, p := range transportParams {
		switch p.Key {
		case "type":
			net = p.Value
		case "host":
			host = p.Value
		case "path":
			path = p.Value
		}
	}

	if net == "http" || net == "tcp" {
		baseParams["net"] = "tcp"
		if net == "http" {
			typ = "http"
		}
	} else {
		baseParams["net"] = net
	}

	for _, addr := range addrs {
		obj := make(map[string]interface{})
		for k, v := range baseParams {
			obj[k] = v
		}

		obj["add"], _ = addr["server"].(string)
		port, _ := addr["server_port"].(float64)
		obj["port"] = fmt.Sprintf("%.0f", port)
		obj["ps"], _ = addr["remark"].(string)
		if typ != "" {
			obj["type"] = typ
		}
		if host != "" {
			obj["host"] = host
		}
		if path != "" {
			obj["path"] = path
		}
		populateVmessTlsParams(obj, addr["tls"])

		jsonStr, _ := json.Marshal(obj)

		uri := fmt.Sprintf("vmess://%s", toBase64(jsonStr))
		links = append(links, uri)
	}
	return links
}

func populateVmessTlsParams(obj map[string]interface{}, tlsConfig interface{}) {
	if tlsMap, ok := tlsConfig.(map[string]interface{}); ok && tlsMap["enabled"].(bool) {
		obj["tls"] = "tls"
		var tlsParams []LinkParam
		getTlsParams(&tlsParams, tlsMap, "allowInsecure")
		for _, p := range tlsParams {
			switch p.Key {
			case "security":
				// ignore, as "tls" is already set
			case "allowInsecure":
				obj["allowInsecure"] = 1
			case "sni":
				obj["sni"] = p.Value
			case "fp":
				obj["fp"] = p.Value
			case "alpn":
				obj["alpn"] = p.Value
			}
		}
	} else {
		obj["tls"] = "none"
	}
}

func toBase64(d []byte) string {
	return base64.StdEncoding.EncodeToString(d)
}

func addParams(uri string, params []LinkParam, remark string) string {
	URL, _ := url.Parse(uri)
	var q []string
	for _, p := range params {
		switch p.Key {
		case "mport", "alpn":
			q = append(q, fmt.Sprintf("%s=%s", p.Key, p.Value))
		default:
			q = append(q, fmt.Sprintf("%s=%s", p.Key, url.QueryEscape(p.Value)))
		}
	}
	URL.RawQuery = strings.Join(q, "&")
	URL.Fragment = remark
	return URL.String()
}

func getTransportParams(t interface{}) []LinkParam {
	var params []LinkParam
	trasport, _ := t.(map[string]interface{})
	var transportType string
	if tt, ok := trasport["type"].(string); ok {
		transportType = tt
	} else {
		transportType = "tcp"
	}
	params = append(params, LinkParam{"type", transportType})
	if transportType == "tcp" {
		return params
	}

	switch transportType {
	case "http":
		if host, ok := trasport["host"].([]interface{}); ok {
			var hosts []string
			for _, v := range host {
				hosts = append(hosts, v.(string))
			}
			params = append(params, LinkParam{"host", strings.Join(hosts, ",")})
		}
		if path, ok := trasport["path"].(string); ok {
			params = append(params, LinkParam{"path", path})
		}
	case "ws":
		if path, ok := trasport["path"].(string); ok {
			params = append(params, LinkParam{"path", path})
		}
		if host := WebSocketHeaders(trasport["headers"])["Host"]; host != "" {
			params = append(params, LinkParam{"host", host})
		}
	case "grpc":
		if serviceName, ok := trasport["service_name"].(string); ok {
			params = append(params, LinkParam{"serviceName", serviceName})
		}
	case "httpupgrade":
		if host, ok := trasport["host"].(string); ok {
			params = append(params, LinkParam{"host", host})
		}
		if path, ok := trasport["path"].(string); ok {
			params = append(params, LinkParam{"path", path})
		}
	}
	return params
}

func getTlsParams(params *[]LinkParam, tls map[string]interface{}, insecureKey string) {
	if reality, ok := tls["reality"].(map[string]interface{}); ok && reality["enabled"].(bool) {
		*params = append(*params, LinkParam{"security", "reality"})
		if pbk, ok := reality["public_key"].(string); ok {
			*params = append(*params, LinkParam{"pbk", pbk})
		}
		if sid, ok := reality["short_id"].(string); ok {
			*params = append(*params, LinkParam{"sid", sid})
		}
	} else {
		*params = append(*params, LinkParam{"security", "tls"})
		if insecure, ok := tls["insecure"].(bool); ok && insecure {
			*params = append(*params, LinkParam{insecureKey, "1"})
		}
		if disableSni, ok := tls["disable_sni"].(bool); ok && disableSni {
			*params = append(*params, LinkParam{"disable_sni", "1"})
		}
	}
	if utls, ok := tls["utls"].(map[string]interface{}); ok {
		if fingerprint, ok := utls["fingerprint"].(string); ok {
			*params = append(*params, LinkParam{"fp", fingerprint})
		}
	}
	if sni, ok := tls["server_name"].(string); ok {
		*params = append(*params, LinkParam{"sni", sni})
	}
	switch alpn := tls["alpn"].(type) {
	case []interface{}:
		alpnList := make([]string, len(alpn))
		for i, v := range alpn {
			alpnList[i] = v.(string)
		}
		*params = append(*params, LinkParam{"alpn", strings.Join(alpnList, ",")})
	case []string:
		*params = append(*params, LinkParam{"alpn", strings.Join(alpn, ",")})
	}
}

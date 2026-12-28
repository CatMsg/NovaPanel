package sub

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/CatMsg/NovaPanel/logger"
	"github.com/CatMsg/NovaPanel/service"
	"github.com/CatMsg/NovaPanel/util"
	"github.com/CatMsg/NovaPanel/util/common"

	"gopkg.in/yaml.v3"
)

type AggregateService struct {
	service.SettingService
	JsonService
	ClashService
}

type aggregateUsage struct {
	upload   int64
	download int64
	total    int64
	expire   int64
}

type aggregateLocalSnapshot struct {
	mode           string
	sources        []string
	selfAggregate  string
	jsonConfig     string
	clashConfig    string
	encode         bool
	updateInterval int
}

func isIPLiteral(host string) bool {
	host = strings.TrimSpace(host)
	host = strings.TrimPrefix(host, "[")
	host = strings.TrimSuffix(host, "]")
	return net.ParseIP(host) != nil
}

func asString(value interface{}) string {
	if value == nil {
		return ""
	}
	switch v := value.(type) {
	case string:
		return strings.TrimSpace(v)
	case json.RawMessage:
		var s string
		if err := json.Unmarshal(v, &s); err == nil {
			return strings.TrimSpace(s)
		}
	case []byte:
		var s string
		if err := json.Unmarshal(v, &s); err == nil {
			return strings.TrimSpace(s)
		}
	}
	return strings.TrimSpace(fmt.Sprint(value))
}

func (a *AggregateService) GetAggregate(format string, host string) (*string, []string, error) {
	return a.GetAggregateContext(context.Background(), format, host)
}

func (a *AggregateService) GetAggregateContext(ctx context.Context, format string, host string) (*string, []string, error) {
	snapshot, err := a.readAggregateLocalSnapshot(host)
	if err != nil {
		return nil, nil, err
	}
	if snapshot.Data.mode != "master" {
		return nil, nil, common.NewError("aggregate subscription is disabled in slave mode")
	}
	ctx, finish := beginAggregateObservation(ctx, snapshot.Version, format, snapshot.Data.sources)
	defer finish()

	switch strings.ToLower(strings.TrimSpace(format)) {
	case "clash":
		proxies, usage, err := a.collectAggregateClashProxiesSnapshot(ctx, snapshot.Data)
		if err != nil {
			return nil, nil, err
		}
		return a.buildAggregateClashProxies(proxies, usage, snapshot.Data.clashConfig, snapshot.Data.updateInterval)
	case "json":
		outbounds, tags, usage, err := a.collectAggregateJSONOutboundsSnapshot(ctx, snapshot.Data)
		if err != nil {
			return nil, nil, err
		}
		return a.buildAggregateJson(outbounds, tags, usage, snapshot.Data.jsonConfig, snapshot.Data.updateInterval)
	}

	links, usage, err := a.collectAggregateLinksSnapshot(ctx, snapshot.Data)
	if err != nil {
		return nil, nil, err
	}

	return a.buildAggregatePlain(links, usage, snapshot.Data.encode, snapshot.Data.updateInterval)
}

func (a *AggregateService) readAggregateLocalSnapshot(host string) (subscriptionSnapshot[aggregateLocalSnapshot], error) {
	return readSubscriptionSnapshot(func() (aggregateLocalSnapshot, error) {
		mode, err := a.SettingService.GetSubMode()
		if err != nil {
			return aggregateLocalSnapshot{}, err
		}
		snapshot := aggregateLocalSnapshot{mode: mode}
		if mode != "master" {
			return snapshot, nil
		}
		snapshot.sources, err = a.SettingService.GetSubMasterSources()
		if err != nil {
			return aggregateLocalSnapshot{}, err
		}
		snapshot.selfAggregate, err = a.selfAggregateURI(host)
		if err != nil {
			return aggregateLocalSnapshot{}, err
		}
		snapshot.jsonConfig, err = a.SettingService.GetSubJsonExt()
		if err != nil {
			return aggregateLocalSnapshot{}, err
		}
		snapshot.clashConfig, err = a.SettingService.GetSubClashExt()
		if err != nil {
			return aggregateLocalSnapshot{}, err
		}
		snapshot.encode, err = a.SettingService.GetSubEncode()
		if err != nil {
			return aggregateLocalSnapshot{}, err
		}
		snapshot.updateInterval, err = a.SettingService.GetSubUpdates()
		if err != nil {
			return aggregateLocalSnapshot{}, err
		}
		return snapshot, nil
	})
}

func (a *AggregateService) buildAggregatePlain(links []string, usage aggregateUsage, encode bool, updateInterval int) (*string, []string, error) {
	result := strings.Join(links, "\n")
	if encode {
		result = base64.StdEncoding.EncodeToString([]byte(result))
	}

	return &result, a.aggregateHeaders(usage, updateInterval), nil
}

func (a *AggregateService) buildAggregateJson(outbounds []map[string]interface{}, outTags []string, usage aggregateUsage, jsonExt string, updateInterval int) (*string, []string, error) {
	jsonConfig := map[string]interface{}{}
	if err := json.Unmarshal([]byte(defaultJson), &jsonConfig); err != nil {
		return nil, nil, err
	}
	a.JsonService.addDefaultOutbounds(&outbounds, &outTags)
	proxyOutbounds, endpoints := splitNativeJSONEndpoints(outbounds)
	jsonConfig["outbounds"] = proxyOutbounds
	if len(endpoints) > 0 {
		jsonConfig["endpoints"] = endpoints
	}
	if err := a.JsonService.addOthersWithConfig(&jsonConfig, jsonExt); err != nil {
		return nil, nil, err
	}

	result, err := json.MarshalIndent(jsonConfig, "", "  ")
	if err != nil {
		return nil, nil, err
	}
	result, err = service.ValidateSingBoxConfig(result)
	if err != nil {
		return nil, nil, err
	}

	return a.aggregateFormatResult(string(result), usage, updateInterval)
}

func (a *AggregateService) buildAggregateClashProxies(proxies []map[string]interface{}, usage aggregateUsage, basicConfig string, updateInterval int) (*string, []string, error) {
	if len(basicConfig) == 0 {
		basicConfig = basicClashConfig
	}

	result, err := a.ClashService.ConvertRawClashProxies(proxies, basicConfig)
	if err != nil {
		return nil, nil, err
	}

	return a.aggregateFormatResult(result, usage, updateInterval)
}

func (a *AggregateService) collectAggregateClashProxiesSnapshot(ctx context.Context, snapshot aggregateLocalSnapshot) ([]map[string]interface{}, aggregateUsage, error) {
	sources := snapshot.sources
	selfAggregateURI := snapshot.selfAggregate

	seen := make(map[string]struct{})
	seenSources := make(map[string]struct{})
	seenProxies := make(map[string]struct{})
	proxies := make([]map[string]interface{}, 0)
	usage := aggregateUsage{}
	failedSources := 0
	for sourceIndex, source := range sources {
		if err := ctx.Err(); err != nil {
			return nil, aggregateUsage{}, err
		}
		if sameSubscriptionSource(source, selfAggregateURI) {
			logger.Warning("aggregate: skip self source")
			continue
		}
		sourceKey := aggregateSourceKey(source)
		if _, exists := seenSources[sourceKey]; exists {
			continue
		}
		seenSources[sourceKey] = struct{}{}

		clashSource, err := subscriptionSourceWithFormat(source, "clash")
		if err != nil {
			failedSources++
			skipAggregateSource(ctx, sourceIndex, "invalid")
			continue
		}
		data, headers, err := util.FetchExternalLinkWithHeadersContext(ctx, clashSource, aggregateSourceTimeout(ctx, len(sources)-sourceIndex))
		if err := ctx.Err(); err != nil {
			return nil, aggregateUsage{}, err
		}
		if err != nil {
			failedSources++
			skipAggregateSource(ctx, sourceIndex, "unavailable")
			continue
		}
		if strings.TrimSpace(data) == "" {
			failedSources++
			skipAggregateSource(ctx, sourceIndex, "empty")
			continue
		}

		sourceProxies, err := clashProxiesFromSource(data)
		if err != nil {
			sourceProxies, err = a.clashProxiesFromPlainSource(data)
		}
		if err != nil {
			failedSources++
			skipAggregateSource(ctx, sourceIndex, "invalid")
			continue
		}
		sourceProxies, err = filterRawClashHTTPProxies(sourceProxies)
		if err != nil {
			failedSources++
			skipAggregateSource(ctx, sourceIndex, "invalid")
			continue
		}
		if len(sourceProxies) == 0 {
			failedSources++
			skipAggregateSource(ctx, sourceIndex, "empty")
			continue
		}
		usable := false
		for _, proxy := range sourceProxies {
			name := rawClashProxyName(proxy)
			if name == "" {
				continue
			}
			fingerprint, err := json.Marshal(proxy)
			if err != nil {
				logger.Warning("aggregate: skip unencodable clash proxy")
				continue
			}
			// Duplicate nodes still make this a valid source.
			usable = true
			if _, exists := seenProxies[string(fingerprint)]; exists {
				continue
			}
			uniqueName := uniqueAggregateTag(name, sourceIndex, seen, nil)
			proxy["name"] = uniqueName
			seen[uniqueName] = struct{}{}
			seenProxies[string(fingerprint)] = struct{}{}
			proxies = append(proxies, proxy)
		}
		if !usable {
			failedSources++
			skipAggregateSource(ctx, sourceIndex, "invalid")
			continue
		}
		usage.addHeader(headers.Get("Subscription-Userinfo"))
	}

	if len(proxies) == 0 {
		if failedSources > 0 {
			return nil, aggregateUsage{}, fmt.Errorf("%w: no available aggregate sources", errUpstreamSubscription)
		}
		return nil, aggregateUsage{}, common.NewError("no clash proxies found")
	}
	return proxies, usage, nil
}

func (a *AggregateService) collectAggregateJSONOutboundsSnapshot(ctx context.Context, snapshot aggregateLocalSnapshot) ([]map[string]interface{}, []string, aggregateUsage, error) {
	sources := snapshot.sources
	localDNSTags := aggregateJSONDNSTags(snapshot.jsonConfig)
	selfAggregateURI := snapshot.selfAggregate

	outbounds := make([]map[string]interface{}, 0)
	tags := make([]string, 0)
	usage := aggregateUsage{}
	failedSources := 0
	seenSources := make(map[string]struct{})
	seenNodes := make(map[string]string)
	seenTags := map[string]struct{}{"proxy": {}, "auto": {}, "direct": {}}
	for sourceIndex, source := range sources {
		if err := ctx.Err(); err != nil {
			return nil, nil, aggregateUsage{}, err
		}
		if sameSubscriptionSource(source, selfAggregateURI) {
			logger.Warning("aggregate: skip self source")
			continue
		}
		sourceKey := aggregateSourceKey(source)
		if _, exists := seenSources[sourceKey]; exists {
			continue
		}
		seenSources[sourceKey] = struct{}{}

		jsonSource, err := subscriptionSourceWithFormat(source, "json")
		if err != nil {
			failedSources++
			skipAggregateSource(ctx, sourceIndex, "invalid")
			continue
		}
		data, headers, err := util.FetchExternalLinkWithHeadersContext(ctx, jsonSource, aggregateSourceTimeout(ctx, len(sources)-sourceIndex))
		if err := ctx.Err(); err != nil {
			return nil, nil, aggregateUsage{}, err
		}
		if err != nil {
			failedSources++
			skipAggregateSource(ctx, sourceIndex, "unavailable")
			continue
		}
		if strings.TrimSpace(data) == "" {
			failedSources++
			skipAggregateSource(ctx, sourceIndex, "empty")
			continue
		}

		sourceOutbounds, structured, parseErr := aggregateJSONOutbounds(data)
		if parseErr != nil {
			failedSources++
			skipAggregateSource(ctx, sourceIndex, "invalid")
			continue
		}
		if !structured {
			links := aggregateValidPlainLinks(data)
			if len(links) == 0 {
				failedSources++
				skipAggregateSource(ctx, sourceIndex, "empty")
				continue
			}
			converted, _, convertErr := a.outboundsFromLinks(links)
			if convertErr == nil && converted != nil && len(*converted) > 0 {
				sourceOutbounds = *converted
			} else {
				if convertErr != nil {
					err = convertErr
				} else {
					err = errors.New("plain subscription contains no supported nodes")
				}
			}
			if err != nil {
				failedSources++
				skipAggregateSource(ctx, sourceIndex, "invalid")
				continue
			}
		}
		if len(sourceOutbounds) == 0 {
			failedSources++
			skipAggregateSource(ctx, sourceIndex, "empty")
			continue
		}
		sourceOutbounds = filterInvalidAggregateJSONOutbounds(sourceOutbounds)
		if len(sourceOutbounds) == 0 {
			failedSources++
			skipAggregateSource(ctx, sourceIndex, "invalid")
			continue
		}
		duplicate := aggregateHasExistingJSONNode(sourceOutbounds, seenNodes)
		previousCount := len(outbounds)
		if err := appendAggregateOutbounds(sourceOutbounds, sourceIndex, localDNSTags, &outbounds, &tags, seenNodes, seenTags); err != nil {
			failedSources++
			skipAggregateSource(ctx, sourceIndex, "invalid")
			continue
		}
		if len(outbounds) == previousCount && !duplicate {
			failedSources++
			skipAggregateSource(ctx, sourceIndex, "invalid")
			continue
		}
		usage.addHeader(headers.Get("Subscription-Userinfo"))
	}

	if len(outbounds) == 0 {
		if failedSources > 0 {
			return nil, nil, aggregateUsage{}, fmt.Errorf("%w: no available aggregate sources", errUpstreamSubscription)
		}
		return nil, nil, aggregateUsage{}, common.NewError("no subscription outbounds found")
	}
	return outbounds, tags, usage, nil
}

func filterInvalidAggregateJSONOutbounds(outbounds []map[string]interface{}) []map[string]interface{} {
	valid := make([]map[string]interface{}, 0, len(outbounds))
	for _, outbound := range outbounds {
		if outbound == nil {
			continue
		}
		config := map[string]interface{}{"outbounds": []map[string]interface{}{outbound}}
		raw, err := json.Marshal(config)
		if err == nil {
			_, err = service.ValidateSingBoxConfig(raw)
		}
		if err != nil {
			logger.Warning("aggregate: skip invalid JSON outbound")
			continue
		}
		valid = append(valid, outbound)
	}
	return valid
}

func aggregateJSONOutbounds(data string) ([]map[string]interface{}, bool, error) {
	trimmed := strings.TrimSpace(data)
	if !strings.HasPrefix(trimmed, "{") {
		return nil, false, nil
	}
	var config map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &config); err != nil {
		return nil, true, err
	}
	rawOutbounds, hasOutbounds := config["outbounds"]
	rawEndpoints, hasEndpoints := config["endpoints"]
	if !hasOutbounds && !hasEndpoints {
		return nil, false, nil
	}
	var rawNodes []json.RawMessage
	if hasOutbounds {
		if err := json.Unmarshal(rawOutbounds, &rawNodes); err != nil {
			return nil, true, err
		}
	}
	if hasEndpoints {
		var endpoints []json.RawMessage
		if err := json.Unmarshal(rawEndpoints, &endpoints); err != nil {
			return nil, true, err
		}
		for _, raw := range endpoints {
			var node map[string]interface{}
			if err := json.Unmarshal(raw, &node); err != nil {
				return nil, true, err
			}
			// Only client endpoints are subscription proxy targets. Do not copy
			// remote server listeners or host/network-specific endpoint state.
			if node["type"] == "masque-client" {
				rawNodes = append(rawNodes, raw)
			}
		}
	}
	outbounds := make([]map[string]interface{}, 0, len(rawNodes))
	for _, rawNode := range rawNodes {
		var outbound map[string]interface{}
		if err := json.Unmarshal(rawNode, &outbound); err != nil {
			return nil, true, err
		}
		if outbound == nil {
			continue
		}
		outbounds = append(outbounds, outbound)
	}
	return outbounds, true, nil
}

func skipAggregateJSONOutbound(outbound map[string]interface{}) bool {
	switch strings.ToLower(strings.TrimSpace(asString(outbound["type"]))) {
	case "", "direct", "selector", "urltest", "dns", "block":
		return true
	default:
		return false
	}
}

func aggregatePlainLinks(data string) []string {
	links := make([]string, 0)
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			links = append(links, line)
		}
	}
	return links
}

// Mirror the JSON deduplication condition so a source containing only
// previously seen nodes is still recognized as a usable source.
func aggregateHasExistingJSONNode(outbounds []map[string]interface{}, seenNodes map[string]string) bool {
	for _, outbound := range outbounds {
		if outbound == nil || skipAggregateJSONOutbound(outbound) || asString(outbound["tag"]) == "" || asString(outbound["detour"]) != "" {
			continue
		}
		fingerprint, err := json.Marshal(outbound)
		if err == nil {
			if _, exists := seenNodes[string(fingerprint)]; exists {
				return true
			}
		}
	}
	return false
}

func aggregateValidPlainLinks(data string) []string {
	var valid []string
	for _, link := range aggregatePlainLinks(data) {
		parsed, err := url.Parse(link)
		// url.Parse also accepts YAML fields such as "server: example.org"
		// as opaque URIs. Share links have an authority even for custom schemes.
		if err != nil || parsed.Scheme == "" || parsed.Hostname() == "" {
			continue
		}
		valid = append(valid, link)
	}
	return valid
}

func appendAggregateOutbounds(sourceOutbounds []map[string]interface{}, sourceIndex int, localDNSTags map[string]struct{}, outbounds *[]map[string]interface{}, tags *[]string, seenNodes map[string]string, seenTags map[string]struct{}) error {
	type candidate struct {
		outbound    map[string]interface{}
		fingerprint string
	}
	tagCounts := make(map[string]int, len(sourceOutbounds))
	for _, outbound := range sourceOutbounds {
		if outbound == nil {
			continue
		}
		if tag := strings.TrimSpace(asString(outbound["tag"])); tag != "" {
			tagCounts[tag]++
		}
	}
	prepared := make([]candidate, 0, len(sourceOutbounds))
	sourceTagToFinal := make(map[string]string)
	tempTags := make(map[string]struct{})
	pendingNodes := make(map[string]string)
	for _, sourceOutbound := range sourceOutbounds {
		if sourceOutbound == nil || skipAggregateJSONOutbound(sourceOutbound) {
			continue
		}
		outbound, err := util.CloneJSONMap(sourceOutbound)
		if err != nil {
			return err
		}
		tag := strings.TrimSpace(asString(outbound["tag"]))
		if tag == "" {
			continue
		}
		fingerprintBytes, err := json.Marshal(outbound)
		if err != nil {
			return err
		}
		fingerprint := string(fingerprintBytes)
		// Detour tags are source-local, so identical raw nodes can use different upstreams.
		if asString(outbound["detour"]) == "" {
			if priorTag, duplicate := seenNodes[fingerprint]; duplicate {
				if tagCounts[tag] == 1 {
					sourceTagToFinal[tag] = priorTag
				}
				continue
			}
		}
		if _, duplicate := pendingNodes[fingerprint]; duplicate {
			continue
		}

		finalTag := uniqueAggregateTag(tag, sourceIndex, seenTags, tempTags)
		if tagCounts[tag] == 1 {
			sourceTagToFinal[tag] = finalTag
		}
		outbound["tag"] = finalTag
		tempTags[finalTag] = struct{}{}
		prepared = append(prepared, candidate{outbound: outbound, fingerprint: fingerprint})
		pendingNodes[fingerprint] = finalTag
	}

	// Start from usable roots and follow reverse detour edges. Cycles and
	// chains leading to a cycle or missing node never become reachable.
	dependents := make(map[string][]int)
	ready := make([]int, 0, len(prepared))
	for index, item := range prepared {
		if resolver := aggregateResolverTag(item.outbound["domain_resolver"]); resolver != "" {
			if _, exists := localDNSTags[resolver]; !exists {
				continue
			}
		}
		if detour := asString(item.outbound["detour"]); detour != "" {
			mapped, exists := sourceTagToFinal[detour]
			if !exists {
				continue
			}
			// A source-local target may have been deduplicated to an earlier source.
			if _, existing := seenTags[mapped]; !existing {
				dependents[mapped] = append(dependents[mapped], index)
				continue
			}
		}
		ready = append(ready, index)
	}
	active := make([]bool, len(prepared))
	for head := 0; head < len(ready); head++ {
		index := ready[head]
		active[index] = true
		ready = append(ready, dependents[asString(prepared[index].outbound["tag"])]...)
	}
	for index, item := range prepared {
		if !active[index] {
			continue
		}
		if detour := strings.TrimSpace(asString(item.outbound["detour"])); detour != "" {
			item.outbound["detour"] = sourceTagToFinal[detour]
		} else {
			seenNodes[item.fingerprint] = asString(item.outbound["tag"])
		}
		seenTags[asString(item.outbound["tag"])] = struct{}{}
		*outbounds = append(*outbounds, item.outbound)
		*tags = append(*tags, asString(item.outbound["tag"]))
	}
	return nil
}

func aggregateResolverTag(value interface{}) string {
	if resolver, ok := value.(map[string]interface{}); ok {
		return strings.TrimSpace(asString(resolver["server"]))
	}
	return strings.TrimSpace(asString(value))
}

func uniqueAggregateTag(tag string, sourceIndex int, usedTags, reserved map[string]struct{}) string {
	if _, exists := usedTags[tag]; !exists {
		if _, exists := reserved[tag]; !exists {
			return tag
		}
	}
	base := fmt.Sprintf("%d.%s", sourceIndex+1, tag)
	candidate := base
	for suffix := 2; ; suffix++ {
		_, used := usedTags[candidate]
		_, held := reserved[candidate]
		if !used && !held {
			return candidate
		}
		candidate = fmt.Sprintf("%s-%d", base, suffix)
	}
}

func aggregateJSONDNSTags(extension string) map[string]struct{} {
	tags := make(map[string]struct{})
	var config map[string]interface{}
	if json.Unmarshal([]byte(extension), &config) != nil {
		return tags
	}
	dns, _ := config["dns"].(map[string]interface{})
	servers, _ := dns["servers"].([]interface{})
	for _, item := range servers {
		server, _ := item.(map[string]interface{})
		if tag := strings.TrimSpace(asString(server["tag"])); tag != "" {
			tags[tag] = struct{}{}
		}
	}
	return tags
}

func aggregateSourceKey(source string) string {
	parsed, err := url.Parse(strings.TrimSpace(source))
	if err != nil {
		return strings.TrimSpace(source)
	}
	query := parsed.Query()
	query.Del("format")
	parsed.RawQuery = query.Encode()
	parsed.Fragment = ""
	return parsed.String()
}

func subscriptionSourceWithFormat(source string, format string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(source))
	if err != nil {
		return "", err
	}
	if parsed.Scheme == "" || parsed.Host == "" {
		return "", common.NewError("invalid subscription source")
	}
	// Retain the exact order and escaping of other parameters for signed URLs.
	// Plain requests use the upstream default unless it has a custom format.
	var query []string
	if parsed.RawQuery != "" {
		for part := range strings.SplitSeq(parsed.RawQuery, "&") {
			key, value, _ := strings.Cut(part, "=")
			if name, _ := url.QueryUnescape(key); name == "format" {
				decoded, _ := url.QueryUnescape(value)
				decoded = strings.TrimSpace(decoded)
				if format != "" || strings.EqualFold(decoded, "clash") || strings.EqualFold(decoded, "json") {
					continue
				}
			}
			query = append(query, part)
		}
	}
	if format != "" {
		query = append(query, "format="+url.QueryEscape(format))
	}
	parsed.RawQuery = strings.Join(query, "&")
	return parsed.String(), nil
}

func clashProxiesFromSource(data string) ([]map[string]interface{}, error) {
	var config struct {
		Proxies []map[string]interface{} `yaml:"proxies"`
	}
	if err := yaml.Unmarshal([]byte(strings.TrimSpace(data)), &config); err != nil {
		return nil, err
	}
	if len(config.Proxies) == 0 {
		return nil, common.NewError("no proxies in clash subscription")
	}
	return config.Proxies, nil
}

func (a *AggregateService) clashProxiesFromPlainSource(data string) ([]map[string]interface{}, error) {
	links := aggregateValidPlainLinks(data)
	if len(links) == 0 {
		return nil, common.NewError("no subscription links found")
	}
	outbounds, _, err := a.outboundsFromLinks(links)
	if err != nil {
		return nil, err
	}
	if outbounds == nil || len(*outbounds) == 0 {
		return nil, common.NewError("no supported subscription links found")
	}
	result, err := a.ClashService.ConvertToClashMeta(outbounds, basicClashConfig)
	if err != nil {
		return nil, err
	}
	proxies, err := clashProxiesFromSource(result)
	if err != nil {
		return nil, err
	}
	if len(proxies) == 0 {
		return nil, common.NewError("no clash proxies found")
	}
	return proxies, nil
}

func (a *AggregateService) aggregateHeaders(usage aggregateUsage, updateInterval int) []string {
	return a.buildSubscriptionHeaders("NovaPanel Aggregate", usage, updateInterval)
}

func (a *AggregateService) buildSubscriptionHeaders(profileTitle string, usage aggregateUsage, updateInterval int) []string {
	if updateInterval <= 0 {
		updateInterval = 12
	}
	return []string{
		"upload=" + strconv.FormatInt(usage.upload, 10) +
			"; download=" + strconv.FormatInt(usage.download, 10) +
			"; total=" + strconv.FormatInt(usage.total, 10) +
			"; expire=" + strconv.FormatInt(usage.expire, 10),
		strconv.Itoa(updateInterval),
		profileTitle,
	}
}

func (a *AggregateService) aggregateFormatResult(result string, usage aggregateUsage, updateInterval int) (*string, []string, error) {
	return &result, a.aggregateHeaders(usage, updateInterval), nil
}

func (a *AggregateService) collectAggregateLinksSnapshot(ctx context.Context, snapshot aggregateLocalSnapshot) ([]string, aggregateUsage, error) {
	sources := snapshot.sources
	selfAggregateURI := snapshot.selfAggregate

	seen := make(map[string]struct{})
	seenSources := make(map[string]struct{})
	links := make([]string, 0)
	usage := aggregateUsage{}
	failedSources := 0
	for sourceIndex, source := range sources {
		if err := ctx.Err(); err != nil {
			return nil, aggregateUsage{}, err
		}
		if sameSubscriptionSource(source, selfAggregateURI) {
			logger.Warning("aggregate: skip self source")
			continue
		}
		sourceKey := aggregateSourceKey(source)
		if _, exists := seenSources[sourceKey]; exists {
			continue
		}
		seenSources[sourceKey] = struct{}{}

		plainSource, err := subscriptionSourceWithFormat(source, "")
		if err != nil {
			failedSources++
			skipAggregateSource(ctx, sourceIndex, "invalid")
			continue
		}
		data, headers, err := util.FetchExternalLinkWithHeadersContext(ctx, plainSource, aggregateSourceTimeout(ctx, len(sources)-sourceIndex))
		if err := ctx.Err(); err != nil {
			return nil, aggregateUsage{}, err
		}
		if err != nil {
			failedSources++
			skipAggregateSource(ctx, sourceIndex, "unavailable")
			continue
		}
		if len(data) == 0 {
			failedSources++
			skipAggregateSource(ctx, sourceIndex, "empty")
			continue
		}

		sourceLinks := aggregateValidPlainLinks(data)
		if len(sourceLinks) == 0 {
			failedSources++
			skipAggregateSource(ctx, sourceIndex, "invalid")
			continue
		}
		usage.addHeader(headers.Get("Subscription-Userinfo"))
		for _, link := range sourceLinks {
			if _, exists := seen[link]; exists {
				continue
			}
			seen[link] = struct{}{}
			links = append(links, link)
		}
	}

	if len(links) == 0 {
		if failedSources > 0 {
			return nil, aggregateUsage{}, fmt.Errorf("%w: no available aggregate sources", errUpstreamSubscription)
		}
		return nil, aggregateUsage{}, common.NewError("no subscription links found")
	}
	return links, usage, nil
}

// Divide the remaining request budget between as-yet-unchecked sources so
// earlier unresponsive servers do not starve every later source. The caller's
// cancellation and total deadline still take precedence.
func aggregateSourceTimeout(ctx context.Context, remaining int) time.Duration {
	const maxSourceTimeout = 15 * time.Second
	const resultReserve = 250 * time.Millisecond
	deadline, ok := ctx.Deadline()
	if !ok || remaining <= 0 {
		return maxSourceTimeout
	}
	budget := (time.Until(deadline) - resultReserve) / time.Duration(remaining)
	if budget <= 0 {
		return time.Nanosecond
	}
	if budget > maxSourceTimeout {
		return maxSourceTimeout
	}
	return budget
}

func (a *AggregateService) selfAggregateURI(host string) (string, error) {
	base, err := a.SettingService.GetFinalSubURI(host)
	if err != nil {
		return "", err
	}
	return util.AppendURLPathSegment(base, "aggregate"), nil
}

// Both the shared route and its tagged variant resolve to this same feed.
func sameSubscriptionSource(source, self string) bool {
	u, err := url.Parse(strings.TrimSpace(source))
	if err != nil {
		return false
	}
	v, err := url.Parse(strings.TrimSpace(self))
	if err != nil || v.Host == "" || !strings.EqualFold(u.Scheme, v.Scheme) || !strings.EqualFold(u.Hostname(), v.Hostname()) {
		return false
	}
	port := func(u *url.URL) string {
		if u.Port() != "" {
			return u.Port()
		}
		if u.Scheme == "https" {
			return "443"
		}
		return "80"
	}
	if port(u) != port(v) {
		return false
	}
	path, base := strings.TrimRight(u.Path, "/"), strings.TrimRight(v.Path, "/")
	if path == base {
		return true
	}
	tag, ok := strings.CutPrefix(path, base+"/")
	return ok && tag != "" && !strings.Contains(tag, "/")
}

func (a *AggregateService) outboundsFromLinks(links []string) (*[]map[string]interface{}, *[]string, error) {
	outbounds := make([]map[string]interface{}, 0)
	outTags := make([]string, 0)

	for index, link := range links {
		outbound, tag, err := util.GetOutbound(link, index)
		if err != nil || len(tag) == 0 {
			if err != nil {
				logger.Warning("aggregate: failed to convert subscription link")
			}
			continue
		}
		outbounds = append(outbounds, *outbound)
		outTags = append(outTags, tag)
	}

	return &outbounds, &outTags, nil
}

func (u *aggregateUsage) addHeader(header string) {
	parsed, ok := parseUserInfo(header)
	if !ok {
		return
	}
	u.upload += parsed.upload
	u.download += parsed.download
	u.total += parsed.total
	u.addExpire(parsed.expire)
}

func (u *aggregateUsage) addExpire(expire int64) {
	if expire <= 0 {
		return
	}
	if u.expire == 0 || expire < u.expire {
		u.expire = expire
	}
}

func parseUserInfo(header string) (aggregateUsage, bool) {
	var usage aggregateUsage
	if len(header) == 0 {
		return usage, false
	}

	found := false
	for _, part := range strings.Split(header, ";") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) != 2 {
			continue
		}
		value, err := strconv.ParseInt(strings.TrimSpace(kv[1]), 10, 64)
		if err != nil {
			continue
		}

		switch strings.ToLower(strings.TrimSpace(kv[0])) {
		case "upload":
			usage.upload = value
			found = true
		case "download":
			usage.download = value
			found = true
		case "total":
			usage.total = value
			found = true
		case "expire":
			usage.expire = value
			found = true
		}
	}

	return usage, found
}

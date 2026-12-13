package core

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/miekg/dns"
	"github.com/sagernet/sing-box/adapter"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/option"
	R "github.com/sagernet/sing-box/route/rule"
	M "github.com/sagernet/sing/common/metadata"
)

type RuleSetRuntimeHealth struct {
	Tag                 string `json:"tag"`
	Loaded              bool   `json:"loaded"`
	ContainsProcessRule bool   `json:"containsProcessRule"`
	ContainsWIFIRule    bool   `json:"containsWifiRule"`
	ContainsIPCIDRRule  bool   `json:"containsIpCidrRule"`
}

type RouteExplainInput struct {
	Domain      string `json:"domain"`
	Destination string `json:"destination"`
	Port        uint16 `json:"port"`
	Inbound     string `json:"inbound"`
	User        string `json:"user"`
	Network     string `json:"network"`
	Protocol    string `json:"protocol"`
	QueryType   string `json:"queryType"`
}

type RouteExplainResult struct {
	Matched     bool              `json:"matched"`
	RuleIndex   int               `json:"ruleIndex"`
	Rule        string            `json:"rule"`
	ActionType  string            `json:"actionType"`
	Action      string            `json:"action"`
	DefaultUsed bool              `json:"defaultUsed"`
	Note        string            `json:"note,omitempty"`
	DNS         *DNSExplainResult `json:"dns,omitempty"`
}

type DNSExplainResult struct {
	Matched       bool   `json:"matched"`
	RuleIndex     int    `json:"ruleIndex"`
	Rule          string `json:"rule,omitempty"`
	ActionType    string `json:"actionType"`
	Action        string `json:"action"`
	Server        string `json:"server,omitempty"`
	ServerType    string `json:"serverType,omitempty"`
	ServerAddress string `json:"serverAddress,omitempty"`
	ServerPort    uint16 `json:"serverPort,omitempty"`
	DefaultUsed   bool   `json:"defaultUsed"`
	QueryType     string `json:"queryType"`
	Note          string `json:"note,omitempty"`
}

type routeDiagnosticRuntime struct {
	router              adapter.Router
	dnsTransportManager adapter.DNSTransportManager
	dnsOptions          *option.DNSOptions
	context             context.Context
}

type selectorController interface {
	Now() string
	All() []string
	SelectOutbound(tag string) bool
}

func RuleSetHealth(tags []string) []RuleSetRuntimeHealth {
	routeDiagnosticMu.RLock()
	defer routeDiagnosticMu.RUnlock()
	runtime := routeDiagnostic
	result := make([]RuleSetRuntimeHealth, 0, len(tags))
	for _, tag := range tags {
		item := RuleSetRuntimeHealth{Tag: tag}
		if runtime.router != nil {
			if ruleSet, loaded := runtime.router.RuleSet(tag); loaded {
				metadata := ruleSet.Metadata()
				item.Loaded = true
				item.ContainsProcessRule = metadata.ContainsProcessOwnerRule || metadata.ContainsProcessPathRule
				item.ContainsWIFIRule = metadata.ContainsWIFIRule
				item.ContainsIPCIDRRule = metadata.ContainsIPCIDRRule
			}
		}
		result = append(result, item)
	}
	return result
}

func ExplainRoute(input RouteExplainInput) (RouteExplainResult, error) {
	routeDiagnosticMu.RLock()
	defer routeDiagnosticMu.RUnlock()
	runtime := routeDiagnostic
	if runtime.router == nil {
		return RouteExplainResult{}, errors.New("core not running")
	}

	network := strings.ToLower(strings.TrimSpace(input.Network))
	if network == "" {
		network = "tcp"
	}
	if network != "tcp" && network != "udp" {
		return RouteExplainResult{}, errors.New("network must be tcp or udp")
	}

	domain := strings.TrimSpace(input.Domain)
	destination := strings.TrimSpace(input.Destination)
	if destination == "" {
		destination = domain
	}
	if destination == "" {
		return RouteExplainResult{}, errors.New("domain or destination is required")
	}

	metadata := adapter.InboundContext{
		Inbound:     strings.TrimSpace(input.Inbound),
		User:        strings.TrimSpace(input.User),
		Network:     network,
		Protocol:    strings.TrimSpace(input.Protocol),
		Domain:      domain,
		Destination: M.ParseSocksaddrHostPort(destination, input.Port),
	}
	if metadata.Destination.IsIPv4() {
		metadata.IPVersion = 4
	} else if metadata.Destination.IsIPv6() {
		metadata.IPVersion = 6
	}

	dnsResult, err := explainDNSWithRuntime(input, runtime)
	if err != nil {
		return RouteExplainResult{}, err
	}

	for index, rule := range runtime.router.Rules() {
		metadata.ResetRuleCache()
		if !rule.Match(&metadata) {
			continue
		}
		action := rule.Action()
		if action.Type() == C.RuleActionTypeSniff || action.Type() == C.RuleActionTypeResolve {
			continue
		}
		return RouteExplainResult{
			Matched:    true,
			RuleIndex:  index,
			Rule:       rule.String(),
			ActionType: action.Type(),
			Action:     action.String(),
			DNS:        dnsResult,
		}, nil
	}

	return RouteExplainResult{
		RuleIndex:   -1,
		DefaultUsed: true,
		Note:        "no final rule matched; route.final/default outbound will be used",
		DNS:         dnsResult,
	}, nil
}

func ExplainDNS(input RouteExplainInput) (*DNSExplainResult, error) {
	routeDiagnosticMu.RLock()
	defer routeDiagnosticMu.RUnlock()
	return explainDNSWithRuntime(input, routeDiagnostic)
}

func explainDNSWithRuntime(input RouteExplainInput, runtime routeDiagnosticRuntime) (*DNSExplainResult, error) {
	before := dnsRuleSetRevisionsWithRuntime(runtime)
	result, err := explainDNSOnce(input, runtime)
	if err == nil {
		result = stableDNSDiagnosticResult(result, before, dnsRuleSetRevisionsWithRuntime(runtime))
	}
	return result, err
}

func stableDNSDiagnosticResult(result *DNSExplainResult, before, after map[string]dnsRuleSetRevision) *DNSExplainResult {
	if result != nil && !maps.Equal(before, after) {
		return &DNSExplainResult{RuleIndex: -1, ActionType: "indeterminate", QueryType: result.QueryType, Note: "DNS rule set changed during diagnosis"}
	}
	return result
}

type dnsRuleSetRevision struct {
	loaded   bool
	revision uint64
}

func dnsRuleSetRevisions() map[string]dnsRuleSetRevision {
	routeDiagnosticMu.RLock()
	defer routeDiagnosticMu.RUnlock()
	return dnsRuleSetRevisionsWithRuntime(routeDiagnostic)
}

func dnsRuleSetRevisionsWithRuntime(runtime routeDiagnosticRuntime) map[string]dnsRuleSetRevision {
	revisions := make(map[string]dnsRuleSetRevision)
	if runtime.dnsOptions == nil || runtime.router == nil {
		return revisions
	}
	var collect func(option.DNSRule)
	collect = func(rule option.DNSRule) {
		if rule.Type == C.RuleTypeLogical {
			for _, nested := range rule.LogicalOptions.Rules {
				collect(nested)
			}
			return
		}
		for _, tag := range rule.DefaultOptions.RawDefaultDNSRule.RuleSet {
			if ruleSet, loaded := runtime.router.RuleSet(tag); loaded {
				revisions[tag] = dnsRuleSetRevision{loaded: true, revision: ruleSet.Metadata().Revision}
			} else {
				revisions[tag] = dnsRuleSetRevision{}
			}
		}
	}
	for _, rule := range runtime.dnsOptions.Rules {
		collect(rule)
	}
	return revisions
}

func explainDNSOnce(input RouteExplainInput, runtime routeDiagnosticRuntime) (*DNSExplainResult, error) {
	domain := strings.TrimSpace(input.Domain)
	if domain == "" {
		return nil, nil
	}
	if runtime.dnsTransportManager == nil {
		return nil, errors.New("DNS router not running")
	}

	queryTypeName := strings.ToUpper(strings.TrimSpace(input.QueryType))
	if queryTypeName == "" {
		queryTypeName = "A"
	}
	queryType, loaded := dns.StringToType[queryTypeName]
	if !loaded {
		return nil, errors.New("unsupported DNS query type")
	}

	metadata := adapter.InboundContext{
		Inbound:   strings.TrimSpace(input.Inbound),
		User:      strings.TrimSpace(input.User),
		Network:   strings.ToLower(strings.TrimSpace(input.Network)),
		Protocol:  strings.TrimSpace(input.Protocol),
		Domain:    domain,
		QueryType: queryType,
	}
	switch queryType {
	case dns.TypeA:
		metadata.IPVersion = 4
	case dns.TypeAAAA:
		metadata.IPVersion = 6
	}

	if runtime.dnsOptions == nil {
		return &DNSExplainResult{
			RuleIndex:   -1,
			DefaultUsed: true,
			QueryType:   queryTypeName,
			Note:        "DNS is not configured",
		}, nil
	}

	rules := make([]adapter.DNSRule, 0, len(runtime.dnsOptions.Rules))
	for index, ruleOptions := range runtime.dnsOptions.Rules {
		rule, err := R.NewDNSRule(runtime.context, factory.NewLogger("dns-diagnostics"), ruleOptions, true, false)
		if err != nil {
			closeDNSDiagnosticRules(rules)
			return nil, fmt.Errorf("parse DNS rule[%d]: %w", index, err)
		}
		if err := rule.Start(); err != nil {
			_ = rule.Close()
			closeDNSDiagnosticRules(rules)
			return nil, fmt.Errorf("initialize DNS rule[%d]: %w", index, err)
		}
		rules = append(rules, rule)
	}
	defer closeDNSDiagnosticRules(rules)

	for index, rule := range rules {
		if reason := dnsRuleMissingContext(runtime.dnsOptions.Rules[index], input, runtime); reason != "" {
			return &DNSExplainResult{RuleIndex: index, Rule: rule.String(), ActionType: "indeterminate", QueryType: queryTypeName, Note: reason}, nil
		}
		metadata.ResetRuleCache()
		if !rule.Match(&metadata) {
			continue
		}
		action := rule.Action()
		if action == nil || action.Type() == C.RuleActionTypeRouteOptions {
			continue
		}

		result := &DNSExplainResult{
			Matched:    true,
			RuleIndex:  index,
			Rule:       rule.String(),
			ActionType: action.Type(),
			Action:     action.String(),
			QueryType:  queryTypeName,
		}
		if action.Type() == C.RuleActionTypeEvaluate {
			result.Note = "evaluate is an intermediate DNS query; the final resolver depends on actual responses"
		}
		if routeAction, ok := action.(*R.RuleActionDNSRoute); ok {
			server, available := describeDNSServer(routeAction.Server, runtime)
			if !available {
				continue
			}
			applyDNSServer(result, server)
		}
		return result, nil
	}

	defaultTransport := runtime.dnsTransportManager.Default()
	result := &DNSExplainResult{
		RuleIndex:   -1,
		DefaultUsed: true,
		QueryType:   queryTypeName,
		Note:        "no DNS rule matched; dns.final/default server will be used",
	}
	if defaultTransport != nil {
		server, _ := describeDNSServer(defaultTransport.Tag(), runtime)
		applyDNSServer(result, server)
	}
	return result, nil
}

func dnsRuleMissingContext(rule option.DNSRule, input RouteExplainInput, runtime routeDiagnosticRuntime) string {
	if rule.Type == C.RuleTypeLogical {
		for _, nested := range rule.LogicalOptions.Rules {
			if reason := dnsRuleMissingContext(nested, input, runtime); reason != "" {
				return reason
			}
		}
		return ""
	}
	match := rule.DefaultOptions.RawDefaultDNSRule
	if len(match.Inbound) > 0 && strings.TrimSpace(input.Inbound) == "" {
		return "DNS rule requires inbound context"
	}
	if len(match.AuthUser) > 0 && strings.TrimSpace(input.User) == "" {
		return "DNS rule requires user context"
	}
	if len(match.Network) > 0 && strings.TrimSpace(input.Network) == "" {
		return "DNS rule requires network context"
	}
	if len(match.Protocol) > 0 && strings.TrimSpace(input.Protocol) == "" {
		return "DNS rule requires protocol context"
	}
	if len(match.SourceIPCIDR) > 0 || match.SourceIPIsPrivate || len(match.SourcePort) > 0 || len(match.SourcePortRange) > 0 || len(match.Port) > 0 || len(match.PortRange) > 0 || len(match.SourceMACAddress) > 0 || len(match.SourceHostname) > 0 {
		return "DNS rule requires source or destination context unavailable to this diagnostic"
	}
	if len(match.ProcessName) > 0 || len(match.ProcessPath) > 0 || len(match.ProcessPathRegex) > 0 || len(match.PackageName) > 0 || len(match.PackageNameRegex) > 0 || len(match.User) > 0 || len(match.UserID) > 0 {
		return "DNS rule requires process context unavailable to this diagnostic"
	}
	if len(match.QueryClientSubnet) > 0 || match.QueryDNSSEC {
		return "DNS rule requires query metadata unavailable to this diagnostic"
	}
	if len(match.NetworkType) > 0 || match.NetworkIsExpensive || match.NetworkIsConstrained || len(match.WIFISSID) > 0 || len(match.WIFIBSSID) > 0 || match.InterfaceAddress != nil || match.NetworkInterfaceAddress != nil || len(match.DefaultInterfaceAddress) > 0 || match.DNSServerAddress != nil || match.DNSSearchDomain != nil || len(match.PreferredBy) > 0 || len(match.Outbound) > 0 || match.ClashMode != "" {
		return "DNS rule requires environmental context unavailable to this diagnostic"
	}
	for _, tag := range match.RuleSet {
		if runtime.router == nil {
			return "DNS rule set cannot be inspected"
		}
		ruleSet, loaded := runtime.router.RuleSet(tag)
		if !loaded {
			return "DNS rule set is not loaded"
		}
		if dnsRuleSetNeedsContext(ruleSet.Metadata()) {
			return "DNS rule set contains conditions requiring runtime context"
		}
	}
	if match.MatchResponse.IsEnabled() || len(match.IPCIDR) > 0 || match.IPIsPrivate || match.IPAcceptAny {
		return "DNS response-dependent rule requires a real query"
	}
	return ""
}

func dnsRuleSetNeedsContext(metadata adapter.RuleSetMetadata) bool {
	return metadata.ContainsDiagnosticContextRule || metadata.ContainsProcessOwnerRule || metadata.ContainsProcessPathRule || metadata.ContainsWIFIRule || metadata.ContainsIPCIDRRule
}

type dnsServerDescription struct {
	tag      string
	typeName string
	address  string
	port     uint16
}

func describeDNSServer(tag string, runtime routeDiagnosticRuntime) (dnsServerDescription, bool) {
	transport, loaded := runtime.dnsTransportManager.Transport(tag)
	if !loaded {
		return dnsServerDescription{}, false
	}
	description := dnsServerDescription{tag: transport.Tag(), typeName: transport.Type()}
	for _, server := range runtime.dnsOptions.Servers {
		if server.Tag != tag {
			continue
		}
		description.address, description.port = configuredDNSServerEndpoint(server)
		break
	}
	return description, true
}

func configuredDNSServerEndpoint(server option.DNSServerOptions) (string, uint16) {
	switch options := server.Options.(type) {
	case *option.RemoteDNSServerOptions:
		return options.Server, options.ServerPort
	case *option.RemoteTLSDNSServerOptions:
		return options.Server, options.ServerPort
	case *option.RemoteHTTPSDNSServerOptions:
		return options.Server, options.ServerPort
	default:
		return "", 0
	}
}

func applyDNSServer(result *DNSExplainResult, server dnsServerDescription) {
	result.Server = server.tag
	result.ServerType = server.typeName
	result.ServerAddress = server.address
	result.ServerPort = server.port
}

func closeDNSDiagnosticRules(rules []adapter.DNSRule) {
	for _, rule := range rules {
		_ = rule.Close()
	}
}

func SelectorState(tag string) (current string, members []string, err error) {
	outboundManagerMu.RLock()
	defer outboundManagerMu.RUnlock()
	if outbound_manager == nil {
		return "", nil, errors.New("core not running")
	}
	outbound, loaded := outbound_manager.Outbound(tag)
	if !loaded {
		return "", nil, errors.New("selector not found")
	}
	selector, ok := outbound.(selectorController)
	if !ok {
		return "", nil, errors.New("outbound is not a selector")
	}
	return selector.Now(), selector.All(), nil
}

func SelectOutbound(selectorTag, memberTag string) error {
	outboundManagerMu.RLock()
	defer outboundManagerMu.RUnlock()
	if outbound_manager == nil {
		return errors.New("core not running")
	}
	outbound, loaded := outbound_manager.Outbound(selectorTag)
	if !loaded {
		return errors.New("selector not found")
	}
	selector, ok := outbound.(selectorController)
	if !ok {
		return errors.New("outbound is not a selector")
	}
	if !selector.SelectOutbound(memberTag) {
		return errors.New("selector member not found")
	}
	return nil
}

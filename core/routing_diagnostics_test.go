package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CatMsg/NovaPanel/database"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/common/srs"
	"github.com/sagernet/sing-box/option"
)

func TestDNSRuleSetNeedsContext(t *testing.T) {
	for _, tc := range []struct {
		metadata adapter.RuleSetMetadata
		want     bool
	}{
		{adapter.RuleSetMetadata{ContainsNonIPCIDRRule: true}, false},
		{adapter.RuleSetMetadata{ContainsProcessOwnerRule: true}, true},
		{adapter.RuleSetMetadata{ContainsProcessPathRule: true}, true},
		{adapter.RuleSetMetadata{ContainsWIFIRule: true}, true},
		{adapter.RuleSetMetadata{ContainsIPCIDRRule: true}, true},
		{adapter.RuleSetMetadata{ContainsDiagnosticContextRule: true}, true},
	} {
		if got := dnsRuleSetNeedsContext(tc.metadata); got != tc.want {
			t.Errorf("metadata=%+v got=%t want=%t", tc.metadata, got, tc.want)
		}
	}
}

func TestExplainDNSConcurrentCoreStop(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "dns-diagnostic-stop.db")); err != nil {
		t.Fatal(err)
	}
	runtime := NewCore()
	config := []byte(`{"log":{"disabled":true},"dns":{"servers":[{"type":"local","tag":"local"}],"rules":[{"domain_suffix":["example.com"],"action":"route","server":"local"}],"final":"local"},"outbounds":[{"type":"direct","tag":"direct"},{"type":"selector","tag":"select","outbounds":["direct"]}],"route":{"final":"direct"}}`)
	if err := runtime.Start(config); err != nil {
		t.Fatal(err)
	}

	const workers = 12
	var wait sync.WaitGroup
	start := make(chan struct{})
	wait.Add(workers)
	for range workers {
		go func() {
			defer wait.Done()
			<-start
			for range 200 {
				_, _ = ExplainDNS(RouteExplainInput{Domain: "www.example.com", QueryType: "A"})
				_, _ = ExplainRoute(RouteExplainInput{Domain: "www.example.com", QueryType: "A"})
				_ = RuleSetHealth([]string{"missing"})
				_, _, _ = SelectorState("select")
				_ = SelectOutbound("select", "direct")
			}
		}()
	}
	close(start)
	time.Sleep(time.Millisecond)
	if err := runtime.Stop(); err != nil {
		t.Errorf("stop core: %v", err)
	}
	wait.Wait()
}

func TestStableDNSDiagnosticResult(t *testing.T) {
	result := &DNSExplainResult{Matched: true, Server: "local", QueryType: "A"}
	before := map[string]dnsRuleSetRevision{"set": {loaded: true, revision: 1}}
	if got := stableDNSDiagnosticResult(result, before, before); got != result {
		t.Fatalf("unchanged revisions should retain result: %#v", got)
	}
	for _, after := range []map[string]dnsRuleSetRevision{
		{"set": {loaded: true, revision: 2}},
		{"set": {}},
		{},
	} {
		got := stableDNSDiagnosticResult(result, before, after)
		if got == nil || got.ActionType != "indeterminate" || got.Server != "" || got.QueryType != "A" {
			t.Fatalf("changed revisions should be indeterminate: %#v", got)
		}
	}
}

func TestExplainDNSWithRuntimeRuleSets(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "dns-ruleset.db")); err != nil {
		t.Fatal(err)
	}
	runtime := NewCore()
	config := []byte(`{"log":{"disabled":true},"dns":{"servers":[{"type":"local","tag":"local"}],"rules":[{"rule_set":["domains"],"action":"route","server":"local"},{"rule_set":["processes"],"action":"route","server":"local"}],"final":"local"},"outbounds":[{"type":"direct","tag":"direct"}],"route":{"final":"direct","rule_set":[{"type":"inline","tag":"domains","rules":[{"domain_suffix":["example.com"]}]},{"type":"inline","tag":"processes","rules":[{"process_name":["browser"]}]}]}}`)
	if err := runtime.Start(config); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := runtime.Stop(); err != nil {
			t.Error(err)
		}
	})
	matched, err := ExplainDNS(RouteExplainInput{Domain: "www.example.com", QueryType: "A"})
	if err != nil || matched == nil || matched.Server != "local" || !matched.Matched {
		t.Fatalf("domain result=%#v err=%v", matched, err)
	}
	unknown, err := ExplainDNS(RouteExplainInput{Domain: "other.invalid", QueryType: "A"})
	if err != nil || unknown == nil || unknown.ActionType != "indeterminate" || unknown.Server != "" {
		t.Fatalf("process result=%#v err=%v", unknown, err)
	}
}

func TestExplainDNSRuleSetMissingNetworkContext(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "dns-network-ruleset.db")); err != nil {
		t.Fatal(err)
	}
	runtime := NewCore()
	config := []byte(`{"log":{"disabled":true},"dns":{"servers":[{"type":"local","tag":"local"}],"rules":[{"rule_set":["network"],"action":"route","server":"local"}],"final":"local"},"outbounds":[{"type":"direct","tag":"direct"}],"route":{"final":"direct","rule_set":[{"type":"inline","tag":"network","rules":[{"network":["udp"]}]}]}}`)
	if err := runtime.Start(config); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := runtime.Stop(); err != nil {
			t.Error(err)
		}
	})
	result, err := ExplainDNS(RouteExplainInput{Domain: "example.com", QueryType: "A"})
	if err != nil || result == nil || result.ActionType != "indeterminate" || result.Server != "" {
		t.Fatalf("network rule set result=%#v err=%v", result, err)
	}
}

func TestExplainDNSRemoteRuleSetUpdate(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "dns-remote-ruleset.db")); err != nil {
		t.Fatal(err)
	}
	var updated atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if updated.Load() {
			_, _ = w.Write([]byte(`{"version":3,"rules":[{"network":["udp"]}]}`))
		} else {
			_, _ = w.Write([]byte(`{"version":3,"rules":[{"domain_suffix":["example.com"]}]}`))
		}
	}))
	t.Cleanup(server.Close)
	runtime := NewCore()
	config := []byte(fmt.Sprintf(`{"log":{"disabled":true},"dns":{"servers":[{"type":"local","tag":"local"}],"rules":[{"rule_set":["remote"],"action":"route","server":"local"}],"final":"local"},"http_clients":[{"tag":"rules"}],"outbounds":[{"type":"direct","tag":"direct"}],"route":{"final":"direct","default_http_client":"rules","rule_set":[{"type":"remote","tag":"remote","format":"source","url":%q,"http_client":"rules","update_interval":"100ms"}]}}`, server.URL))
	if err := runtime.Start(config); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := runtime.Stop(); err != nil {
			t.Error(err)
		}
	})
	input := RouteExplainInput{Domain: "www.example.com", QueryType: "A"}
	initialRevisions := dnsRuleSetRevisions()
	result, err := ExplainDNS(input)
	if err != nil || result == nil || !result.Matched || result.Server != "local" {
		t.Fatalf("initial rule set result=%#v err=%v", result, err)
	}
	updated.Store(true)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		result, err = ExplainDNS(input)
		if err == nil && result != nil && result.ActionType == "indeterminate" && result.Server == "" && dnsRuleSetRevisions()["remote"].revision > initialRevisions["remote"].revision {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("updated rule set result=%#v err=%v", result, err)
}

func TestExplainDNSLocalRuleSetUpdate(t *testing.T) {
	dir := t.TempDir()
	if err := database.InitDB(filepath.Join(dir, "dns-local-ruleset.db")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rules.json")
	if err := os.WriteFile(path, []byte(`{"version":3,"rules":[{"domain_suffix":["example.com"]}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	runtime := NewCore()
	config := []byte(fmt.Sprintf(`{"log":{"disabled":true},"dns":{"servers":[{"type":"local","tag":"local"}],"rules":[{"rule_set":["local-set"],"action":"route","server":"local"}],"final":"local"},"outbounds":[{"type":"direct","tag":"direct"}],"route":{"final":"direct","rule_set":[{"type":"local","tag":"local-set","format":"source","path":%q}]}}`, path))
	if err := runtime.Start(config); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := runtime.Stop(); err != nil {
			t.Error(err)
		}
	})
	input := RouteExplainInput{Domain: "www.example.com", QueryType: "A"}
	result, err := ExplainDNS(input)
	if err != nil || result == nil || !result.Matched || result.Server != "local" {
		t.Fatalf("initial rule set result=%#v err=%v", result, err)
	}
	if err := os.WriteFile(path, []byte(`{"version":3,"rules":[{"network":["udp"]}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		result, err = ExplainDNS(input)
		if err == nil && result != nil && result.ActionType == "indeterminate" && result.Server == "" {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("updated rule set result=%#v err=%v", result, err)
}

func TestExplainDNSBinaryRuleSet(t *testing.T) {
	dir := t.TempDir()
	if err := database.InitDB(filepath.Join(dir, "dns-binary-ruleset.db")); err != nil {
		t.Fatal(err)
	}
	var source option.PlainRuleSetCompat
	if err := json.Unmarshal([]byte(`{"version":3,"rules":[{"domain_suffix":["example.com"]}]}`), &source); err != nil {
		t.Fatal(err)
	}
	var compiled bytes.Buffer
	if err := srs.Write(&compiled, source.Options, source.Version); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rules.srs")
	if err := os.WriteFile(path, compiled.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	runtime := NewCore()
	config := []byte(fmt.Sprintf(`{"log":{"disabled":true},"dns":{"servers":[{"type":"local","tag":"local"}],"rules":[{"rule_set":["binary"],"action":"route","server":"local"}],"final":"local"},"outbounds":[{"type":"direct","tag":"direct"}],"route":{"final":"direct","rule_set":[{"type":"local","tag":"binary","format":"binary","path":%q}]}}`, path))
	if err := runtime.Start(config); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := runtime.Stop(); err != nil {
			t.Error(err)
		}
	})
	result, err := ExplainDNS(RouteExplainInput{Domain: "www.example.com", QueryType: "A"})
	if err != nil || result == nil || !result.Matched || result.Server != "local" {
		t.Fatalf("binary domain rule set result=%#v err=%v", result, err)
	}
	var updated option.PlainRuleSetCompat
	if err := json.Unmarshal([]byte(`{"version":3,"rules":[{"network":["udp"]}]}`), &updated); err != nil {
		t.Fatal(err)
	}
	compiled.Reset()
	if err := srs.Write(&compiled, updated.Options, updated.Version); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, compiled.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		result, err = ExplainDNS(RouteExplainInput{Domain: "www.example.com", QueryType: "A"})
		if err == nil && result != nil && result.ActionType == "indeterminate" && result.Server == "" {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("updated binary rule set result=%#v err=%v", result, err)
}

func TestExplainRouteIncludesMatchedDNSServer(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "routing-diagnostics.db")); err != nil {
		t.Fatalf("initialize database: %v", err)
	}
	runtime := NewCore()
	config := []byte(`{
		"log":{"disabled":true},
		"dns":{
			"servers":[
				{"type":"local","tag":"dns-local"},
				{"type":"udp","tag":"dns-media","server":"138.2.89.178","server_port":53}
			],
			"rules":[{"domain_suffix":["netflix.com"],"action":"route","server":"dns-media"}],
			"final":"dns-local"
		},
		"outbounds":[{"type":"direct","tag":"direct"}],
		"route":{"final":"direct"}
	}`)
	if err := runtime.Start(config); err != nil {
		t.Fatalf("start core: %v", err)
	}
	t.Cleanup(func() {
		if err := runtime.Stop(); err != nil {
			t.Errorf("stop core: %v", err)
		}
	})

	result, err := ExplainRoute(RouteExplainInput{
		Domain:    "www.netflix.com",
		Port:      53,
		Network:   "udp",
		Protocol:  "dns",
		QueryType: "A",
	})
	if err != nil {
		t.Fatalf("explain route: %v", err)
	}
	if result.DNS == nil {
		t.Fatal("expected DNS diagnosis")
	}
	if !result.DNS.Matched || result.DNS.DefaultUsed {
		t.Fatalf("expected matched DNS rule: %#v", result.DNS)
	}
	if result.DNS.Server != "dns-media" || result.DNS.ServerType != "udp" {
		t.Fatalf("unexpected DNS server: %#v", result.DNS)
	}
	if result.DNS.ServerAddress != "138.2.89.178" || result.DNS.ServerPort != 53 {
		t.Fatalf("unexpected DNS endpoint: %#v", result.DNS)
	}

	dnsOnly, err := ExplainDNS(RouteExplainInput{
		Domain: "www.netflix.com", Inbound: "", User: "", Protocol: "dns", QueryType: "AAAA",
	})
	if err != nil {
		t.Fatalf("explain DNS rule: %v", err)
	}
	if dnsOnly == nil || dnsOnly.Server != "dns-media" {
		t.Fatalf("expected DNS-only diagnosis to select dns-media: %#v", dnsOnly)
	}

	defaultResult, err := ExplainRoute(RouteExplainInput{
		Domain:    "example.com",
		Port:      53,
		Network:   "udp",
		Protocol:  "dns",
		QueryType: "A",
	})
	if err != nil {
		t.Fatalf("explain default DNS route: %v", err)
	}
	if defaultResult.DNS == nil || !defaultResult.DNS.DefaultUsed {
		t.Fatalf("expected default DNS server: %#v", defaultResult.DNS)
	}
	if defaultResult.DNS.Server != "dns-local" || defaultResult.DNS.ServerType != "local" {
		t.Fatalf("unexpected default DNS server: %#v", defaultResult.DNS)
	}
}

func TestExplainDNSEvaluateDoesNotClaimFinalResolver(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "dns-evaluate.db")); err != nil {
		t.Fatal(err)
	}
	runtime := NewCore()
	config := []byte(`{"log":{"disabled":true},"dns":{"servers":[{"type":"local","tag":"local"}],"rules":[{"domain_suffix":["example.com"],"action":"evaluate","server":"local"}],"final":"local"},"outbounds":[{"type":"direct","tag":"direct"}],"route":{"final":"direct"}}`)
	if err := runtime.Start(config); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := runtime.Stop(); err != nil {
			t.Error(err)
		}
	})
	result, err := ExplainDNS(RouteExplainInput{Domain: "www.example.com", QueryType: "A"})
	if err != nil {
		t.Fatal(err)
	}
	if result == nil || result.ActionType != "evaluate" || result.Server != "" || result.Note == "" || result.DefaultUsed {
		t.Fatalf("unexpected evaluate diagnostic: %#v", result)
	}
}

func TestDNSRuleMissingContext(t *testing.T) {
	for _, tc := range []struct {
		name, rule string
		input      RouteExplainInput
		want       bool
	}{
		{"missing inbound", `{"inbound":["proxy"],"action":"route","server":"local"}`, RouteExplainInput{}, true},
		{"provided inbound", `{"inbound":["proxy"],"action":"route","server":"local"}`, RouteExplainInput{Inbound: "proxy"}, false},
		{"missing user", `{"auth_user":["alice"],"action":"route","server":"local"}`, RouteExplainInput{}, true},
		{"nested missing user", `{"type":"logical","mode":"or","rules":[{"auth_user":["alice"]},{"domain":["example.com"]}],"action":"route","server":"local"}`, RouteExplainInput{}, true},
		{"response", `{"match_response":true,"action":"route","server":"local"}`, RouteExplainInput{}, true},
		{"destination CIDR", `{"ip_cidr":["203.0.113.0/24"],"action":"route","server":"local"}`, RouteExplainInput{}, true},
		{"private response address", `{"ip_is_private":true,"action":"route","server":"local"}`, RouteExplainInput{}, true},
		{"any response address", `{"ip_accept_any":true,"action":"route","server":"local"}`, RouteExplainInput{}, true},
		{"missing network", `{"network":"udp","action":"route","server":"local"}`, RouteExplainInput{}, true},
		{"provided network", `{"network":"udp","action":"route","server":"local"}`, RouteExplainInput{Network: "udp"}, false},
		{"source port", `{"source_port":[1234],"action":"route","server":"local"}`, RouteExplainInput{}, true},
		{"process name", `{"process_name":["browser"],"action":"route","server":"local"}`, RouteExplainInput{}, true},
		{"query dnssec", `{"query_dnssec":true,"action":"route","server":"local"}`, RouteExplainInput{}, true},
		{"wifi ssid", `{"wifi_ssid":["example"],"action":"route","server":"local"}`, RouteExplainInput{}, true},
		{"network type", `{"network_type":["wifi"],"action":"route","server":"local"}`, RouteExplainInput{}, true},
		{"clash mode", `{"clash_mode":"direct","action":"route","server":"local"}`, RouteExplainInput{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var rule option.DNSRule
			if err := rule.UnmarshalJSONContext(context.Background(), []byte(tc.rule)); err != nil {
				t.Fatal(err)
			}
			if got := dnsRuleMissingContext(rule, tc.input, routeDiagnosticRuntime{}) != ""; got != tc.want {
				t.Fatalf("missing = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestExplainDNSResponseAddressRuleIsIndeterminate(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "dns-response-address.db")); err != nil {
		t.Fatal(err)
	}
	runtime := NewCore()
	config := []byte(`{"log":{"disabled":true},"dns":{"servers":[{"type":"local","tag":"local"},{"type":"local","tag":"fallback"}],"rules":[{"domain_suffix":["example.com"],"ip_cidr":["203.0.113.0/24"],"action":"route","server":"local"}],"final":"fallback"},"outbounds":[{"type":"direct","tag":"direct"}],"route":{"final":"direct"}}`)
	if err := runtime.Start(config); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := runtime.Stop(); err != nil {
			t.Error(err)
		}
	})
	result, err := ExplainDNS(RouteExplainInput{Domain: "www.example.com", QueryType: "A"})
	if err != nil || result == nil || result.ActionType != "indeterminate" || result.Server != "" || result.DefaultUsed {
		t.Fatalf("response-address-dependent result=%#v err=%v", result, err)
	}
}

func TestExplainDNSMissingUserIsIndeterminate(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "dns-missing-user.db")); err != nil {
		t.Fatal(err)
	}
	runtime := NewCore()
	config := []byte(`{"log":{"disabled":true},"dns":{"servers":[{"type":"local","tag":"local"}],"rules":[{"auth_user":["alice"],"action":"route","server":"local"}],"final":"local"},"outbounds":[{"type":"direct","tag":"direct"}],"route":{"final":"direct"}}`)
	if err := runtime.Start(config); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := runtime.Stop(); err != nil {
			t.Error(err)
		}
	})
	result, err := ExplainDNS(RouteExplainInput{Domain: "example.com", QueryType: "A"})
	if err != nil || result == nil || result.ActionType != "indeterminate" || result.DefaultUsed || result.Server != "" {
		t.Fatalf("result=%#v err=%v", result, err)
	}
}

func TestConfiguredDNSServerEndpoint(t *testing.T) {
	tests := []struct {
		name    string
		options any
		address string
		port    uint16
	}{
		{
			name: "udp",
			options: &option.RemoteDNSServerOptions{DNSServerAddressOptions: option.DNSServerAddressOptions{
				Server: "138.2.89.178", ServerPort: 53,
			}},
			address: "138.2.89.178",
			port:    53,
		},
		{
			name: "tls",
			options: &option.RemoteTLSDNSServerOptions{RemoteDNSServerOptions: option.RemoteDNSServerOptions{
				DNSServerAddressOptions: option.DNSServerAddressOptions{Server: "dns.example.com", ServerPort: 853},
			}},
			address: "dns.example.com",
			port:    853,
		},
		{
			name: "https",
			options: &option.RemoteHTTPSDNSServerOptions{RemoteTLSDNSServerOptions: option.RemoteTLSDNSServerOptions{
				RemoteDNSServerOptions: option.RemoteDNSServerOptions{
					DNSServerAddressOptions: option.DNSServerAddressOptions{Server: "doh.example.com", ServerPort: 443},
				},
			}},
			address: "doh.example.com",
			port:    443,
		},
		{name: "local", options: &option.LocalDNSServerOptions{}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			address, port := configuredDNSServerEndpoint(option.DNSServerOptions{Options: test.options})
			if address != test.address || port != test.port {
				t.Fatalf("unexpected endpoint %q:%d", address, port)
			}
		})
	}
}

func TestApplyDNSServer(t *testing.T) {
	result := &DNSExplainResult{}
	applyDNSServer(result, dnsServerDescription{
		tag:      "dns-media",
		typeName: "udp",
		address:  "138.2.89.178",
		port:     53,
	})

	if result.Server != "dns-media" || result.ServerType != "udp" {
		t.Fatalf("unexpected DNS result identity: %#v", result)
	}
	if result.ServerAddress != "138.2.89.178" || result.ServerPort != 53 {
		t.Fatalf("unexpected DNS result endpoint: %#v", result)
	}
}

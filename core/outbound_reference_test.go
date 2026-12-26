package core

import (
	"context"
	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common/json"
	"testing"
)

type referenceEndpoint struct{ *lifecycleTestEndpoint }

func (e *referenceEndpoint) DeriveOutbound(raw json.RawMessage) (adapter.Outbound, error) {
	return &lifecycleTestComponent{tag: e.tag + string(raw), deps: []string{e.tag}, trace: e.trace}, nil
}
func TestParameterizedReferences(t *testing.T) {
	m, ep, scope := newLifecycleTestManagers()
	defer scope.Close()
	var trace []string
	base := &referenceEndpoint{&lifecycleTestEndpoint{&lifecycleTestComponent{tag: "wg", trace: &trace}}}
	ctx := context.Background()
	var first, second, again string
	ref := option.OutboundReference{Tag: "wg", Parameters: json.RawMessage(`{"peer":"west"}`)}
	for _, target := range []*string{&first, &again, &m.defaultTag} {
		if err := m.BindReference(ref, target); err != nil {
			t.Fatal(err)
		}
	}
	other := option.OutboundReference{Tag: "wg", Parameters: json.RawMessage(`{"peer":"east"}`)}
	if err := m.BindReference(other, &second); err != nil {
		t.Fatal(err)
	}
	if err := ep.create(ctx, func(context.Context) (adapter.Endpoint, error) { return base, nil }, nil); err != nil {
		t.Fatal(err)
	}
	if err := m.resolveReferences(ctx); err != nil {
		t.Fatal(err)
	}
	if first == second || first == "" || first != again || m.defaultTag != first || len(m.Outbounds()) != 2 {
		t.Fatal(first, second, again)
	}
	if err := m.validateRemoval("wg"); err == nil {
		t.Fatal("allowed removal of active reference provider")
	}
	var late string
	if err := m.BindReference(ref, &late); err != nil || late != first {
		t.Fatal(err, late)
	}
	if err := m.BindReference(option.OutboundReference{Tag: "wg", Parameters: json.RawMessage(`{"peer":"other"}`)}, &late); err == nil {
		t.Fatal("late unbound reference accepted")
	}
}

func TestParameterizedWireGuardStartup(t *testing.T) {
	initHTTPProxyTestDatabase(t)
	box := startHTTPProxyTestBox(t, []byte(`{
 "log":{"disabled":true},
 "endpoints":[{"type":"wireguard","tag":"wg","system":false,"on_demand":true,
 "address":["10.0.0.1/32"], "private_key":"AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE=",
 "peers":[
 {"tag":"east","address":"127.0.0.1","port":12345,"public_key":"AgICAgICAgICAgICAgICAgICAgICAgICAgICAgICAgI="},
 {"tag":"west","address":"127.0.0.1","port":12346,"public_key":"AwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwM="}]}],
 "outbounds":[{"type":"selector","tag":"group","outbounds":[{"tag":"wg","peer":"west"},{"tag":"wg","peer":"east"}],"default":{"tag":"wg","peer":"east"}}],
 "route":{"final":{"tag":"wg","peer":"west"}}
 }`))
	if got := box.Outbound().Default().Tag(); got != "wg[peer=west]" {
		t.Fatal(got)
	}
	group, ok := box.Outbound().Outbound("group")
	// sing-box represents the first peer with the endpoint itself.
	if !ok || group.(adapter.OutboundGroup).Selected("tcp").Tag() != "wg" {
		t.Fatal("selector did not resolve the first WireGuard peer")
	}
}

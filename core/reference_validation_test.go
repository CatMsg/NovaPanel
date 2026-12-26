package core

import (
	"github.com/sagernet/sing-box/option"
	"strings"
	"testing"
)

func TestReferencePreflight(t *testing.T) {
	const prefix = `{"endpoints":[{"type":"wireguard","tag":"wg","peers":[{"tag":"first"},{"tag":"second"}]}],`
	for _, tc := range []struct{ body, want string }{
		{`"route":{"final":{"tag":"wg","peer":"second"}}`, ""},
		{`"route":{"rules":[{"network":"tcp","outbound":{"tag":"wg","peer":"missing"}}]}`, "unknown WireGuard peer"},
		{`"outbounds":[{"type":"socks","tag":"test","server":"localhost","server_port":1234,"detour":{"tag":"wg","peer":"missing"}}]`, "unknown WireGuard peer"},
		{`"outbounds":[{"type":"selector","tag":"s","outbounds":["wg",{"tag":"wg","peer":"first"}]}]`, "duplicate outbound member"},
		{`"outbounds":[{"type":"selector","tag":"s","outbounds":["wg"],"default":{"tag":"wg","peer":"second"}}]`, "not a group member"},
		{`"outbounds":[{"type":"selector","tag":"s","outbounds":["wg",{"tag":"wg","peer":"second"}],"default":{"tag":"wg","peer":"first"}}]`, ""},
	} {
		err := ValidateConfig([]byte(prefix + tc.body + "}"))
		if (tc.want == "" && err != nil) || (tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want))) {
			t.Errorf("%s: expected %q, got %v", tc.body, tc.want, err)
		}
	}
}

func TestTailscaleDialerPreflight(t *testing.T) {
	d := &option.DialerOptions{Detour: option.OutboundReference{Tag: "wg"}}
	for _, opts := range []option.TailscaleEndpointOptions{
		{DERPRegion: 1, DisableControlDERPServers: true},
		{DERPDialer: d},
		{WireGuardDialer: d, ListenPort: 1234},
	} {
		if validateTailscaleDialers(&opts) == nil {
			t.Fatal("accepted conflicting dialer")
		}
	}
	if err := validateTailscaleDialers(&option.TailscaleEndpointOptions{DERPRegion: 1, DERPDialer: d}); err != nil {
		t.Fatal(err)
	}
}

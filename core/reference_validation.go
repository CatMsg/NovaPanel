package core

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sagernet/sing-box/option"
)

// Match the identities produced by DeriveOutbound without starting network services.
type targetIdentity struct{ tag, peer, exit string }

func validateParameterizedTargets(cfg *option.Options) error {
	peers := map[string]map[string]int{}
	tails := map[string]bool{}
	for _, ep := range cfg.Endpoints {
		switch opts := ep.Options.(type) {
		case *option.WireGuardEndpointOptions:
			tags := map[string]int{}
			legacy := false
			for i, p := range opts.Peers {
				legacy = legacy || len(p.AllowedIPs) > 0
				if p.Tag == "" {
					continue
				}
				if _, ok := tags[p.Tag]; ok {
					return fmt.Errorf("%s: duplicate WireGuard peer %q", ep.Tag, p.Tag)
				}
				tags[p.Tag] = i
			}
			if legacy && len(tags) > 0 {
				return fmt.Errorf("%s: WireGuard peer tags conflict with allowed_ips", ep.Tag)
			}
			peers[ep.Tag] = tags
		case *option.TailscaleEndpointOptions:
			tails[ep.Tag] = true
			if err := validateTailscaleDialers(opts); err != nil {
				return fmt.Errorf("%s: %w", ep.Tag, err)
			}
		}
	}
	resolve := func(r option.OutboundReference) (targetIdentity, error) {
		id := targetIdentity{tag: r.Tag}
		if len(r.Parameters) == 0 {
			return id, nil
		}
		var params map[string]string
		if err := json.Unmarshal(r.Parameters, &params); err != nil || len(params) != 1 {
			return id, fmt.Errorf("invalid parameters for %q", r.Tag)
		}
		if peer := params["peer"]; peer != "" {
			i, ok := peers[r.Tag][peer]
			if !ok {
				return id, fmt.Errorf("unknown WireGuard peer %q on %q", peer, r.Tag)
			}
			// The first peer and the plain endpoint tag select the same outbound.
			if i != 0 {
				id.peer = peer
			}
		} else if exit := params["exit_node"]; tails[r.Tag] && strings.TrimSpace(exit) != "" {
			id.exit = exit
		} else {
			return id, fmt.Errorf("unsupported outbound parameters for %q", r.Tag)
		}
		return id, nil
	}
	checkDialer := func(tag string, opts any) error {
		if d, ok := opts.(option.DialerOptionsWrapper); ok {
			if _, err := resolve(d.TakeDialerOptions().Detour); err != nil {
				return fmt.Errorf("%s.detour: %w", tag, err)
			}
		}
		return nil
	}
	for _, ep := range cfg.Endpoints {
		if err := checkDialer(ep.Tag, ep.Options); err != nil {
			return err
		}
		if t, ok := ep.Options.(*option.TailscaleEndpointOptions); ok {
			for _, d := range []*option.DialerOptions{t.DERPDialer, t.WireGuardDialer} {
				if d != nil {
					if err := checkDialer(ep.Tag, d); err != nil {
						return err
					}
				}
			}
		}
	}
	if cfg.Route != nil {
		for i, r := range cfg.Route.Rules {
			action := r.DefaultOptions.RuleAction
			if r.Type == "logical" {
				action = r.LogicalOptions.RuleAction
			}
			ref := action.RouteOptions.Outbound
			if action.Action == "bypass" {
				ref = action.BypassOptions.Outbound
			}
			if _, err := resolve(ref); err != nil {
				return fmt.Errorf("route.rules[%d]: %w", i, err)
			}
		}
		if _, err := resolve(cfg.Route.Final); err != nil {
			return fmt.Errorf("route.final: %w", err)
		}
	}
	for _, client := range cfg.HTTPClients {
		if _, err := resolve(client.Detour); err != nil {
			return fmt.Errorf("http_client %q: %w", client.Tag, err)
		}
	}
	for _, ob := range cfg.Outbounds {
		if err := checkDialer(ob.Tag, ob.Options); err != nil {
			return err
		}
		var members []option.OutboundReference
		var def option.OutboundReference
		switch g := ob.Options.(type) {
		case *option.SelectorOutboundOptions:
			members, def = g.Outbounds, g.Default
		case *option.URLTestOutboundOptions:
			members = g.Outbounds
		default:
			continue
		}
		seen := map[targetIdentity]bool{}
		for _, m := range members {
			id, err := resolve(m)
			if err != nil {
				return fmt.Errorf("%s: %w", ob.Tag, err)
			}
			if parameterized, exists := seen[id]; exists && (parameterized || len(m.Parameters) > 0) {
				return fmt.Errorf("%s: duplicate outbound member %q", ob.Tag, m.Tag)
			}
			seen[id] = len(m.Parameters) > 0
		}
		if def.Tag != "" {
			id, err := resolve(def)
			if err != nil {
				return fmt.Errorf("%s.default: %w", ob.Tag, err)
			}
			if _, exists := seen[id]; !exists {
				return fmt.Errorf("%s.default: selected target is not a group member", ob.Tag)
			}
		}
	}
	return nil
}

func validateTailscaleDialers(o *option.TailscaleEndpointOptions) error {
	if o.DERPRegion != 0 && (len(o.DERPServers) > 0 || o.DisableControlDERPServers) {
		return fmt.Errorf("derp_region conflicts with derp_servers or disable_control_derp_servers")
	}
	for _, s := range o.DERPServers {
		if strings.TrimSpace(s.Server) == "" {
			return fmt.Errorf("empty DERP server")
		}
	}
	if d := o.DERPDialer; d != nil && len(o.DERPServers) == 0 && (o.DisableControlDERPServers || (d.Detour.Tag != "" && o.DERPRegion == 0)) {
		return fmt.Errorf("derp_dialer requires a DERP server or compatible region")
	}
	if d := o.WireGuardDialer; d != nil && d.Detour.Tag != "" && (o.ListenPort != 0 || o.RelayServerPort != nil) {
		return fmt.Errorf("wireguard_dialer.detour conflicts with listen_port or relay_server_port")
	}
	return nil
}

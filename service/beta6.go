package service

import (
	"fmt"
	"strings"
)

func removedService(kind string) bool { return kind == "ocm" || kind == "ccm" }

func outboundTag(value any) string {
	if ref, ok := value.(map[string]any); ok {
		return stringValue(ref["tag"])
	}
	return stringValue(value)
}

func outboundTags(value any) []string {
	if items, ok := value.([]any); ok {
		tags := make([]string, 0, len(items))
		for _, item := range items {
			if tag := outboundTag(item); tag != "" {
				tags = append(tags, tag)
			}
		}
		return tags
	}
	if tag := outboundTag(value); tag != "" {
		return []string{tag}
	}
	return stringList(value)
}

func migrateBeta6(config map[string]any) error {
	for _, ep := range objectList(config["endpoints"]) {
		if ep["type"] != "masque-client" {
			continue
		}
		if old, ok := ep["capsule_include_context_id"]; ok {
			delete(ep, "capsule_include_context_id")
			if old == nil {
				continue
			}
			include, ok := old.(bool)
			if !ok {
				return fmt.Errorf("capsule_include_context_id must be boolean")
			}
			if next, exists := ep["disable_capsule_context_id"]; exists && next != !include {
				return fmt.Errorf("conflicting MASQUE capsule context ID options")
			}
			ep["disable_capsule_context_id"] = !include
		}
	}
	for _, ob := range objectList(config["outbounds"]) {
		if ob["type"] != "naive" {
			continue
		}
		if old, ok := ob["quic_session_receive_window"]; ok {
			delete(ob, "quic_session_receive_window")
			if old == nil {
				continue
			}
			if next, exists := ob["connection_receive_window"]; exists && fmt.Sprint(next) != fmt.Sprint(old) {
				return fmt.Errorf("conflicting Naive receive windows")
			}
			ob["connection_receive_window"] = old
		}
	}
	for _, in := range objectList(config["inbounds"]) {
		if in["type"] != "tailcat" {
			continue
		}
		servers := objectList(in["derp_servers"])
		if single, ok := in["derp_servers"].(map[string]any); ok {
			servers = []map[string]any{single}
		}
		for _, srv := range servers {
			for old, next := range map[string]string{"host": "server", "derp_port": "server_port"} {
				if v, ok := srv[old]; ok {
					if other, exists := srv[next]; exists && fmt.Sprint(other) != fmt.Sprint(v) {
						return fmt.Errorf("conflicting Tailcat %s and %s", old, next)
					}
					srv[next] = v
					delete(srv, old)
				}
			}
			if name := stringValue(srv["cert_name"]); name != "" {
				if srv["tls"] != nil {
					return fmt.Errorf("conflicting Tailcat cert_name and tls")
				}
				srv["tls"] = map[string]any{"enabled": true, "server_name": name}
			}
			delete(srv, "cert_name")
			for _, key := range []string{"ipv4", "ipv6"} {
				if strings.TrimSpace(stringValue(srv[key])) != "" {
					return fmt.Errorf("tailcat %s is no longer supported; configure server and tls.server_name explicitly", key)
				}
				delete(srv, key)
			}
		}
	}
	return nil
}

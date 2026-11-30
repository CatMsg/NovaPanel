package util

import "strings"

// WebSocketHeaders converts sing-box header values into Mihomo's string map.
func WebSocketHeaders(value interface{}) map[string]string {
	headers, _ := value.(map[string]interface{})
	result := make(map[string]string, len(headers))
	for key, raw := range headers {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		var values []string
		switch v := raw.(type) {
		case string:
			values = []string{v}
		case []string:
			values = append(values, v...)
		case []interface{}:
			for _, item := range v {
				if s, ok := item.(string); ok {
					values = append(values, s)
				}
			}
		}
		nonEmpty := values[:0]
		for _, v := range values {
			if v = strings.TrimSpace(v); v != "" {
				nonEmpty = append(nonEmpty, v)
			}
		}
		if len(nonEmpty) == 0 {
			continue
		}
		switch {
		case strings.EqualFold(key, "Host"):
			if _, exists := result["Host"]; !exists || key == "Host" {
				result["Host"] = nonEmpty[0]
			}
		case strings.EqualFold(key, "Cookie"):
			result[key] = strings.Join(nonEmpty, "; ")
		default:
			result[key] = strings.Join(nonEmpty, ", ")
		}
	}
	return result
}

func WebSocketEarlyData(transport map[string]interface{}) (int, string) {
	size, _ := integerValue(transport["max_early_data"])
	header, _ := transport["early_data_header_name"].(string)
	return size, strings.TrimSpace(header)
}

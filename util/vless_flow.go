package util

const VLESSVisionFlow = "xtls-rprx-vision"

// EffectiveVLESSFlow resolves only the inbound's explicit Flow selection.
func EffectiveVLESSFlow(inbound map[string]interface{}, tlsEnabled bool) string {
	if !tlsEnabled || inbound["flow"] != VLESSVisionFlow {
		return ""
	}
	if transport, _ := inbound["transport"].(map[string]interface{}); transport != nil {
		if kind, _ := transport["type"].(string); kind != "" {
			return ""
		}
	}
	return VLESSVisionFlow
}

package model

import (
	"encoding/json"
)

type Inbound struct {
	Id   uint   `json:"id" form:"id" gorm:"primaryKey;autoIncrement"`
	Type string `json:"type" form:"type"`
	Tag  string `json:"tag" form:"tag" gorm:"unique"`

	ExcludeFromSub bool `json:"exclude_from_sub" form:"exclude_from_sub" gorm:"default:false;not null"`

	// Foreign key to tls table
	TlsId uint `json:"tls_id" form:"tls_id"`
	Tls   *Tls `json:"tls" form:"tls" gorm:"foreignKey:TlsId;references:Id;-:migration"`

	// MASQUE owns its ECDSA identity. Keep the private material out of every
	// API/subscription JSON representation while persisting it with the inbound.
	MasqueTLSCertificate string `json:"-" form:"-" gorm:"type:TEXT"`
	MasqueTLSKey         string `json:"-" form:"-" gorm:"type:TEXT"`

	Addrs   json.RawMessage `json:"addrs" form:"addrs"`
	OutJson json.RawMessage `json:"out_json" form:"out_json"`
	Options json.RawMessage `json:"-" form:"-"`
}

func (i *Inbound) UnmarshalJSON(data []byte) error {
	var err error
	var raw map[string]interface{}
	if err = json.Unmarshal(data, &raw); err != nil {
		return err
	}
	i.ExcludeFromSub = false

	// Extract fixed fields and store the rest in Options
	if val, exists := raw["id"].(float64); exists {
		i.Id = uint(val)
	}
	delete(raw, "id")
	i.Type, _ = raw["type"].(string)
	delete(raw, "type")
	i.Tag, _ = raw["tag"].(string)
	delete(raw, "tag")

	// TlsId
	if val, exists := raw["tls_id"].(float64); exists {
		i.TlsId = uint(val)
	}
	delete(raw, "tls_id")
	i.ExcludeFromSub, _ = raw["exclude_from_sub"].(bool)
	delete(raw, "exclude_from_sub")
	delete(raw, "tls")
	delete(raw, "users")

	// Addrs
	i.Addrs, _ = json.MarshalIndent(raw["addrs"], "", "  ")
	delete(raw, "addrs")

	// OutJson
	i.OutJson, _ = json.MarshalIndent(raw["out_json"], "", "  ")
	delete(raw, "out_json")

	// Remaining fields
	i.Options, err = json.MarshalIndent(raw, "", "  ")
	return err
}

// MarshalJSON customizes marshalling
func (i Inbound) MarshalJSON() ([]byte, error) {
	// Combine fixed fields and dynamic fields into one map
	combined := make(map[string]interface{})
	combined["type"] = i.Type
	combined["tag"] = i.Tag
	if i.Tls != nil {
		tlsServer, err := i.Tls.ServerConfig()
		if err != nil {
			return nil, err
		}
		if i.Type == "tuic" {
			var tls map[string]interface{}
			if err := json.Unmarshal(tlsServer, &tls); err != nil {
				return nil, err
			}
			combined["tls"] = ensureTuicALPN(tls)
		} else {
			combined["tls"] = tlsServer
		}
	}

	if i.Options != nil {
		var restFields map[string]json.RawMessage
		if err := json.Unmarshal(i.Options, &restFields); err != nil {
			return nil, err
		}

		for k, v := range restFields {
			if k == "exclude_from_sub" {
				continue
			}
			combined[k] = v
		}
	}

	// `http_version` is a panel-side hint for Naive subscription generation.
	// It is not part of sing-box Naive inbound config, so strip it before
	// handing the payload to the core.
	if i.Type == "naive" {
		delete(combined, "http_version")
	}
	delete(combined, "exclude_from_sub")

	return json.Marshal(combined)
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

func (i Inbound) MarshalFull() (*map[string]interface{}, error) {
	combined := make(map[string]interface{})
	combined["id"] = i.Id
	combined["type"] = i.Type
	combined["tag"] = i.Tag
	combined["tls_id"] = i.TlsId
	combined["exclude_from_sub"] = i.ExcludeFromSub
	combined["addrs"] = i.Addrs
	combined["out_json"] = i.OutJson

	if i.Options != nil {
		var restFields map[string]interface{}
		if err := json.Unmarshal(i.Options, &restFields); err != nil {
			return nil, err
		}

		for k, v := range restFields {
			if k == "exclude_from_sub" {
				continue
			}
			combined[k] = v
		}
	}
	return &combined, nil
}

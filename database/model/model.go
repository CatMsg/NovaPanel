package model

import "encoding/json"

type Setting struct {
	Id    uint   `json:"id" form:"id" gorm:"primaryKey;autoIncrement"`
	Key   string `json:"key" form:"key"`
	Value string `json:"value" form:"value"`
}

type Tls struct {
	Id     uint            `json:"id" form:"id" gorm:"primaryKey;autoIncrement"`
	Name   string          `json:"name" form:"name"`
	Server json.RawMessage `json:"server" form:"server"`
	Client json.RawMessage `json:"client" form:"client"`
}

type User struct {
	Id         uint   `json:"id" form:"id" gorm:"primaryKey;autoIncrement"`
	Username   string `json:"username" form:"username"`
	Password   string `json:"-" form:"-"`
	LastLogins string `json:"lastLogin"`
}

type Client struct {
	Id             uint            `json:"id" form:"id" gorm:"primaryKey;autoIncrement"`
	Enable         bool            `json:"enable" form:"enable"`
	ManualDisabled bool            `json:"-" gorm:"default:false;not null"`
	Name           string          `json:"name" form:"name"`
	Config         json.RawMessage `json:"config,omitempty" form:"config"`
	Inbounds       json.RawMessage `json:"inbounds" form:"inbounds"`
	Links          json.RawMessage `json:"links,omitempty" form:"links"`
	Volume         int64           `json:"volume" form:"volume"`
	Expiry         int64           `json:"expiry" form:"expiry"`
	UploadLimit    int64           `json:"uploadLimit" form:"uploadLimit" gorm:"default:0;not null"`
	DownloadLimit  int64           `json:"downloadLimit" form:"downloadLimit" gorm:"default:0;not null"`
	Down           int64           `json:"down" form:"down"`
	Up             int64           `json:"up" form:"up"`
	Desc           string          `json:"desc" form:"desc"`
	Group          string          `json:"group" form:"group"`

	// Delay start and periodic reset
	DelayStart           bool            `json:"delayStart" form:"delayStart" gorm:"default:false;not null"`
	AutoReset            bool            `json:"autoReset" form:"autoReset" gorm:"default:false;not null"`
	ResetDays            int             `json:"resetDays" form:"resetDays" gorm:"default:0;not null"`
	NextReset            int64           `json:"nextReset" form:"nextReset" gorm:"default:0;not null"`
	TotalUp              int64           `json:"totalUp" form:"totalUp" gorm:"default:0;not null"`
	TotalDown            int64           `json:"totalDown" form:"totalDown" gorm:"default:0;not null"`
	History              json.RawMessage `json:"history,omitempty" form:"history" gorm:"type:TEXT"`
	ResetScheduleChanged *bool           `json:"resetScheduleChanged,omitempty" gorm:"-"`
	ResetUsage           bool            `json:"resetUsage,omitempty" gorm:"-"`
}

type ClientHistoryEntry struct {
	DateTime      int64    `json:"dateTime"`
	Domain        string   `json:"domain"`
	Destination   string   `json:"destination,omitempty"`
	SourceIP      string   `json:"sourceIp,omitempty"`
	SourceIPs     []string `json:"sourceIps,omitempty"`
	SourceIPScope string   `json:"sourceIpScope,omitempty"`
	Inbound       string   `json:"inbound,omitempty"`
	Outbound      string   `json:"outbound,omitempty"`
	Network       string   `json:"network,omitempty"`
	Protocol      string   `json:"protocol,omitempty"`
}

type Stats struct {
	Id        uint64 `json:"id" gorm:"primaryKey;autoIncrement"`
	DateTime  int64  `json:"dateTime"`
	Resource  string `json:"resource"`
	Tag       string `json:"tag"`
	Direction bool   `json:"direction"`
	Traffic   int64  `json:"traffic"`
}

type Changes struct {
	Id       uint64          `json:"id" gorm:"primaryKey;autoIncrement"`
	DateTime int64           `json:"dateTime"`
	Actor    string          `json:"actor"`
	Key      string          `json:"key"`
	Action   string          `json:"action"`
	Obj      json.RawMessage `json:"obj"`
}

type Tokens struct {
	Id     uint   `json:"id" form:"id" gorm:"primaryKey;autoIncrement"`
	Desc   string `json:"desc" form:"desc"`
	Token  string `json:"token" form:"token"`
	Expiry int64  `json:"expiry" form:"expiry"`
	UserId uint   `json:"userId" form:"userId"`
	User   *User  `json:"user" gorm:"foreignKey:UserId;references:Id"`
}

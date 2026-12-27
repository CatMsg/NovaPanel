package sub

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/database/model"
)

func TestSubscriptionPeerAndOS(t *testing.T) {
	for _, tc := range []struct {
		peer, header, want string
		cf                 bool
	}{
		{"104.16.0.9:443", "8.8.8.8", "8.8.8.8", true},
		{"[2606:4700::1]:443", "2001:4860::1", "2001:4860::1", true},
		{"127.0.0.1:9999", "8.8.8.8", "127.0.0.1", false},
		{"104.16.0.9:443", "127.0.0.1", "104.16.0.9", false},
		{"104.16.0.9:443", "1.1.1.1,8.8.8.8", "104.16.0.9", false},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = tc.peer
		r.Header.Set("CF-Connecting-IP", tc.header)
		if got, cf := subscriptionIP(r); got != tc.want || cf != tc.cf {
			t.Fatal(got, cf)
		}
	}
	for ua, want := range map[string]string{"Mihomo/1.19.35": "", "Shadowrocket/3000 (iPhone; CPU iPhone OS 18_3 like Mac OS X)": "iOS 18.3", "Linux; Android 14": "Android 14", "Mac OS X 14_5": "macOS 14.5", "Windows NT 10.0": "Windows NT 10.0"} {
		if got := accessOS(ua); got != want {
			t.Fatal(ua, got)
		}
	}
}

func TestSubscriptionDetailsHistory(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "history.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })
	db := database.GetDB()
	client := model.Client{Name: "alice", Up: 5, Down: 6, TotalUp: 10, TotalDown: 20}
	if err := db.Create(&client).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	insert := func(id uint, stamp int64, ip, version, system string) {
		if err := db.Exec("INSERT INTO subscription_events(client_id,app,version,ip,format,os,via_cf,at) VALUES (?,'Mihomo',?,?,'clash',?,1,?)", id, version, ip, system, stamp).Error; err != nil {
			t.Fatal(err)
		}
	}
	insert(0, now-31*86400, "192.0.2.2", "1", "Linux")
	for range 50 {
		insert(client.Id, now, "192.0.2.1", "1", "Linux")
	}
	insert(client.Id, now, "192.0.2.3", "2", "Android 14")
	d, err := SubscriptionDetails(client.Id, 0)
	if err != nil || len(d.Events) != 50 || d.Next == 0 || d.Activity == nil || d.Activity.Up != 15 || d.Activity.Down != 26 {
		t.Fatalf("%v %+v %d", err, d.Activity, len(d.Events))
	}
	if e := d.Events[0]; !e.IPChanged || !e.OSChanged || !e.VersionChanged || !e.ViaCF || e.OS != "Android 14" {
		t.Fatalf("%+v", e)
	}
	if d.Events[1].IPChanged || d.Events[1].VersionChanged {
		t.Fatal("false change")
	}
	next, err := SubscriptionDetails(client.Id, d.Next)
	if err != nil || len(next.Events) != 1 || next.Next != 0 {
		t.Fatal(err, next)
	}
	database.PruneSubscriptionEvents()
	agg, err := SubscriptionDetails(0, 0)
	if err != nil || len(agg.Events) != 0 || agg.Activity != nil || len(agg.Summary) != 1 || agg.Summary[0].IP != "" {
		t.Fatal(err, agg)
	}
	if err := db.Delete(&client).Error; err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := db.Table("subscription_events").Count(&count).Error; err != nil || count != 0 {
		t.Fatal(count, err)
	}
}

func TestAccessOfflineGeo(t *testing.T) {
	d := AccessDetails{Events: []AccessEvent{{IP: "81.2.69.160"}, {IP: "1.0.0.1"}, {IP: "127.0.0.1"}}}
	d.enrich(t.TempDir())
	if d.CityDB || d.ASNDB {
		t.Fatal("expected no databases")
	}
	if dir := os.Getenv("NOVAPANEL_TEST_GEO_DIR"); dir != "" {
		d.enrich(dir)
		if !strings.Contains(d.Events[0].Geo, "London") || !strings.Contains(d.Events[1].Geo, "AS") || d.Events[2].Geo != "" {
			t.Fatal(d.Events)
		}
	}
}

func TestDBIPLocalLookup(t *testing.T) {
	dir := os.Getenv("NOVAPANEL_TEST_DBIP_DIR")
	if dir == "" {
		t.Skip("set NOVAPANEL_TEST_DBIP_DIR to test optional DB-IP data")
	}
	d := AccessDetails{Events: []AccessEvent{{IP: "8.8.8.8"}, {IP: "2606:4700:4700::1111"}}}
	d.enrich(dir)
	if !d.CityDB || !d.ASNDB || !d.DBIP || !strings.Contains(d.Events[0].Geo, "AS15169") || !strings.Contains(d.Events[1].Geo, "AS13335") {
		t.Fatal(d.Events)
	}
	for _, e := range d.Events {
		t.Log(e.Geo)
	}
}

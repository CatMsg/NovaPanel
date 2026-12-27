package service

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/CatMsg/NovaPanel/database"
)

func TestActivityFleetPartialResults(t *testing.T) {
	initFleetInboundTestDB(t)
	for _, age := range []int{2, 8} {
		if err := database.GetDB().Exec(`INSERT INTO network_activity(client_id,ended,payload) VALUES(1,?,?)`, time.Now().AddDate(0, 0, -age).Unix(), `{"user":"local-user","source":"192.0.2.1:80"}`).Error; err != nil {
			t.Fatal(err)
		}
	}
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/apiv2/network-activity" || r.URL.Query().Get("days") != "7" || r.Header.Get("Token") != "test-token-a" {
			t.Errorf("unexpected request %s", r.URL)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"success":true,"obj":[{"user":"remote-user","source":"192.0.2.3:80","status":200,"target":"/test","endedAt":"2026-01-02T00:00:00Z"}]}`))
	}))
	defer good.Close()
	bad := httptest.NewServer(http.NotFoundHandler())
	defer bad.Close()
	f := &FleetService{}
	if err := f.SaveFleet([]FleetServerInput{{ID: "remote", Name: "remote", URL: good.URL, Token: "test-token-a", Enabled: true}, {ID: "legacy", Name: "legacy", URL: bad.URL, Token: "test-token-b", Enabled: true}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.GetFleetActivity(2); err == nil {
		t.Fatal("invalid period accepted")
	}
	got, err := f.GetFleetActivity(7)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Sessions) != 2 || len(got.Errors) != 1 || got.Errors["legacy"] == "" {
		t.Fatalf("%+v", got)
	}
	for _, s := range got.Sessions {
		switch s.ServerID {
		case "remote":
			if s.SourceIP != "192.0.2.3" || s.Status != 200 || s.Target != "/test" || s.EndedAt == nil {
				t.Fatalf("%+v", s)
			}
		case "local":
			if s.SourceIP != "192.0.2.1" || s.User != "local-user" {
				t.Fatalf("%+v", s)
			}
		default:
			t.Fatal(s.ServerID)
		}
	}
}

package api

import (
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CatMsg/NovaPanel/database"
	"github.com/gin-gonic/gin"
)

func TestSubscriptionAccessScope(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "scope.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })
	if err := database.GetDB().Exec(`INSERT INTO subscription_access VALUES
 (0,'Mihomo','1.19.35','192.0.2.1','clash',1,2,3),
 (42,'Shadowrocket','3000','192.0.2.2','raw',1,2,4)`).Error; err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	handler := &APIHandler{}
	router.GET("/api/:getAction", handler.getHandler)
	for _, tc := range [][3]string{{"scope=aggregate", "Mihomo", "Shadowrocket"}, {"id=42", "Shadowrocket", "Mihomo"}, {"id=0", "invalid client id", "Mihomo"}, {"id=invalid", "invalid client id", "Shadowrocket"}} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("GET", "/api/subscription-access?"+tc[0], nil))
		if !strings.Contains(w.Body.String(), tc[1]) || strings.Contains(w.Body.String(), tc[2]) {
			t.Fatalf("%s: %s", tc[0], w.Body.String())
		}
	}
}

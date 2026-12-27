package cmd

import (
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/CatMsg/NovaPanel/config"
	mmdb "github.com/oschwald/maxminddb-golang/v2"
)

// Only the explicit CLI command contacts DB-IP. No visitor data is sent.
func updateGeoIP() error {
	dir := filepath.Join(config.GetDBFolderPath(), "geoip")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	client := http.Client{Timeout: 5 * time.Minute, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	now := time.Now().UTC()
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	for _, kind := range []string{"city", "asn"} {
		if err := downloadGeoIP(&client, dir, kind, month); err != nil {
			return err
		}
	}
	return nil
}

func downloadGeoIP(client *http.Client, dir, kind string, month time.Time) error {
	for i := 0; i < 2; i++ {
		date := month.AddDate(0, -i, 0).Format("2006-01")
		url := fmt.Sprintf("https://download.db-ip.com/free/dbip-%s-lite-%s.mmdb.gz", kind, date)
		resp, err := client.Get(url)
		if err != nil {
			return err
		}
		if resp.StatusCode == 404 && i == 0 {
			resp.Body.Close()
			continue
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return fmt.Errorf("DB-IP %s: HTTP %d", kind, resp.StatusCode)
		}
		if err := installGeoIP(resp.Body, dir, kind); err != nil {
			return fmt.Errorf("DB-IP %s: %w", kind, err)
		}
		fmt.Printf("Installed DB-IP %s Lite %s in %s\n", kind, date, dir)
		return nil
	}
	return fmt.Errorf("DB-IP %s unavailable", kind)
}

func installGeoIP(src io.Reader, dir, kind string) error {
	gz, err := gzip.NewReader(io.LimitReader(src, 256<<20))
	if err != nil {
		return err
	}
	defer gz.Close()
	tmp, err := os.CreateTemp(dir, ".geoip-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	const limit = 512 << 20
	n, err := io.Copy(tmp, io.LimitReader(gz, limit+1))
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if n > limit {
		return fmt.Errorf("database too large")
	}
	db, err := mmdb.Open(tmp.Name())
	if err != nil {
		return err
	}
	dbType := strings.ToLower(db.Metadata.DatabaseType)
	db.Close()
	if !strings.Contains(dbType, kind) {
		return fmt.Errorf("unexpected MMDB type %q", dbType)
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, "dbip-"+kind+"-lite.mmdb"))
}

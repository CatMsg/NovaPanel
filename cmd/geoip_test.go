package cmd

import (
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

func TestGeoIPInstall(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "dbip-city-lite.mmdb")
	if err := os.WriteFile(target, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	compressed := func(data []byte) *bytes.Buffer {
		var b bytes.Buffer
		gz := gzip.NewWriter(&b)
		if _, err := gz.Write(data); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		return &b
	}
	if err := installGeoIP(compressed([]byte("invalid")), dir, "city"); err == nil {
		t.Fatal("accepted invalid MMDB")
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "original" {
		t.Fatal("old file lost", err)
	}
	if testdir := os.Getenv("NOVAPANEL_TEST_GEO_DIR"); testdir != "" {
		for k, name := range map[string]string{"city": "GeoIP2-City", "asn": "GeoLite2-ASN"} {
			data, err := os.ReadFile(filepath.Join(testdir, name+".mmdb"))
			if err != nil {
				t.Fatal(err)
			}
			if err := installGeoIP(compressed(data), dir, k); err != nil {
				t.Fatal(err)
			}
		}
	}
}
